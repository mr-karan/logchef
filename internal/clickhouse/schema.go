package clickhouse

// Table/schema introspection: table metadata, columns, engine parsing, sort keys.

import (
	"context"
	"fmt"
	"strings"
	"time"

	clickhouseparser "github.com/AfterShip/clickhouse-sql-parser/parser"

	"github.com/mr-karan/logchef/pkg/models"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"golang.org/x/sync/errgroup"
)

// ExtendedColumnInfo provides detailed column metadata, including nullability,
// primary key status, default expressions, and comments, supplementing models.ColumnInfo.
type ExtendedColumnInfo struct {
	Name              string `json:"name"`
	Type              string `json:"type"`
	IsNullable        bool   `json:"is_nullable"`
	IsPrimaryKey      bool   `json:"is_primary_key"`
	DefaultExpression string `json:"default_expression,omitempty"`
	Comment           string `json:"comment,omitempty"`
}

// TableInfo represents comprehensive metadata about a ClickHouse table, including
// engine details, column definitions (basic and extended), sorting keys, and the CREATE statement.
type TableInfo struct {
	Database     string               `json:"database"`
	Name         string               `json:"name"`
	Engine       string               `json:"engine"`                  // e.g., "MergeTree", "Distributed"
	EngineParams []string             `json:"engine_params,omitempty"` // Parameters extracted from engine_full.
	Columns      []models.ColumnInfo  `json:"columns"`                 // Basic column info (Name, Type).
	ExtColumns   []ExtendedColumnInfo `json:"ext_columns,omitempty"`   // Detailed column info.
	SortKeys     []string             `json:"sort_keys"`               // Parsed sorting key columns.
	CreateQuery  string               `json:"create_query,omitempty"`  // Full CREATE TABLE statement.
}

// GetTableInfo retrieves detailed metadata about a table, including handling
// for Distributed tables by inspecting the underlying local table.
func (c *Client) GetTableInfo(ctx context.Context, database, table string) (*TableInfo, error) {
	start := time.Now()
	defer func() {
		c.logger.Debug("table info query completed",
			"duration_ms", time.Since(start).Milliseconds(),
			"database", database,
			"table", table,
		)
	}()

	info, err := c.getBaseTableInfo(ctx, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to get base table info: %w", err)
	}
	if isDistributed(info) {
		info.SortKeys = c.localSortKeys(ctx, info)
	}
	return info, nil
}

// getBaseTableInfo retrieves the fundamental metadata for a table from system tables.
func (c *Client) getBaseTableInfo(ctx context.Context, database, table string) (*TableInfo, error) {
	var (
		info       *TableInfo
		extColumns []ExtendedColumnInfo
		extErr     error
	)
	// A failed engine query is fatal and cancels the columns query. A failed
	// columns query has a fallback, so it must not cancel the engine query.
	group, groupCtx := errgroup.WithContext(ctx)
	group.Go(func() (err error) {
		info, err = c.getTableEngine(groupCtx, database, table)
		return err
	})
	group.Go(func() error {
		extColumns, extErr = c.getExtendedColumns(groupCtx, database, table)
		return nil
	})
	if err := group.Wait(); err != nil {
		return nil, err
	}

	var columns []models.ColumnInfo
	if extErr != nil {
		c.logger.Warn("failed to get extended column info",
			"error", extErr,
			"database", database,
			"table", table,
		)
		var err error
		columns, err = c.getColumns(ctx, database, table)
		if err != nil {
			return nil, err
		}
	} else {
		columns = make([]models.ColumnInfo, len(extColumns))
		for i, col := range extColumns {
			columns[i] = models.ColumnInfo{Name: col.Name, Type: col.Type}
		}
	}
	info.Columns = withColumnDescriptions(columns, extColumns)
	info.ExtColumns = extColumns
	return info, nil
}

// getExtendedColumns retrieves detailed column metadata from system.columns.
// This function handles version compatibility by checking available columns.
func (c *Client) getExtendedColumns(ctx context.Context, database, table string) ([]ExtendedColumnInfo, error) {
	// Use a simpler query that works across more ClickHouse versions
	// The is_nullable column is not available in all versions
	query := `
		SELECT
			name, type,
			is_in_primary_key,
			default_expression,
			comment
		FROM system.columns
		WHERE database = ? AND table = ?
		ORDER BY position
	`
	var columns []ExtendedColumnInfo
	err := c.queryMetadata(ctx, query, func(rows driver.Rows) error {
		for rows.Next() {
			var col ExtendedColumnInfo
			err := rows.Scan(
				&col.Name, &col.Type,
				&col.IsPrimaryKey,
				&col.DefaultExpression,
				&col.Comment,
			)
			if err != nil {
				return fmt.Errorf("failed to scan extended column: %w", err)
			}
			// Determine nullability from the type string since is_nullable column may not be available
			col.IsNullable = strings.HasPrefix(strings.TrimPrefix(col.Type, "LowCardinality("), "Nullable(")
			columns = append(columns, col)
		}
		return rows.Err()
	}, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to query extended columns: %w", err)
	}
	return columns, nil
}

// getTableEngine retrieves what system.tables holds about a table: its engine,
// CREATE statement and, for the MergeTree family, sort keys.
func (c *Client) getTableEngine(ctx context.Context, database, table string) (*TableInfo, error) {
	query := `
		SELECT engine, engine_full, create_table_query, sorting_key
		FROM system.tables
		WHERE database = ? AND name = ?
	`
	info := &TableInfo{Database: database, Name: table}
	var engineFull, sortingKey string
	err := c.queryMetadata(ctx, query, func(rows driver.Rows) error {
		if rows.Next() {
			if scanErr := rows.Scan(&info.Engine, &engineFull, &info.CreateQuery, &sortingKey); scanErr != nil {
				return fmt.Errorf("failed to scan table engine: %w", scanErr)
			}
		} else {
			if rowsErr := rows.Err(); rowsErr != nil {
				return rowsErr
			}
			return fmt.Errorf("table %s.%s not found in system.tables", database, table)
		}
		return rows.Err()
	}, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to query table engine: %w", err)
	}

	if strings.HasPrefix(info.Engine, "Distributed") {
		info.EngineParams = parseEngineParams(engineFull)
	}
	if strings.Contains(info.Engine, "MergeTree") {
		info.SortKeys = ParseSortKeys(sortingKey)
	}
	return info, nil
}

// getColumns retrieves basic column name and type information.
func (c *Client) getColumns(ctx context.Context, database, table string) ([]models.ColumnInfo, error) {
	query := `
		SELECT name, type
		FROM system.columns
		WHERE database = ? AND table = ?
		ORDER BY position
	`
	var columns []models.ColumnInfo
	err := c.queryMetadata(ctx, query, func(rows driver.Rows) error {
		for rows.Next() {
			var col models.ColumnInfo
			if err := rows.Scan(&col.Name, &col.Type); err != nil {
				return fmt.Errorf("failed to scan column: %w", err)
			}
			columns = append(columns, col)
		}
		return rows.Err()
	}, database, table)
	if err != nil {
		return nil, fmt.Errorf("failed to query columns: %w", err)
	}
	return columns, nil
}

// queryMetadata keeps consumption and closing inside the query metrics lifecycle.
func (c *Client) queryMetadata(ctx context.Context, query string, consume func(driver.Rows) error, args ...any) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(DefaultQueryTimeout)*time.Second+queryTimeoutGrace)
	defer cancel()
	return c.executeQueryWithHooks(ctx, query, func(hookCtx context.Context) (err error) {
		rows, err := c.queryOwn(hookCtx, DefaultQueryTimeout, query, args...)
		if err != nil {
			return err
		}
		defer func() {
			if err != nil {
				cancel()
			}
			if closeErr := rows.Close(); err == nil {
				err = closeErr
			}
		}()
		return consume(rows)
	})
}

// isDistributed reports whether info names the local table behind it.
func isDistributed(info *TableInfo) bool {
	return info.Engine == "Distributed" && len(info.EngineParams) >= 3
}

// localSortKeys returns the sort keys of the local table behind a Distributed
// table, which can itself be Distributed. It returns nil when it cannot read
// that table or the references form a cycle.
func (c *Client) localSortKeys(ctx context.Context, info *TableInfo) []string {
	visited := make(map[[2]string]bool)
	for isDistributed(info) {
		visited[[2]string{info.Database, info.Name}] = true
		cluster, localDB, localTable := info.EngineParams[0], info.EngineParams[1], info.EngineParams[2]
		var err error
		if visited[[2]string{localDB, localTable}] {
			err = fmt.Errorf("cyclic Distributed table reference: %s.%s", localDB, localTable)
		} else {
			info, err = c.getTableEngine(ctx, localDB, localTable)
		}
		if err != nil {
			c.logger.Warn("failed to get underlying table info for distributed table",
				"error", err,
				"cluster", cluster,
				"local_db", localDB,
				"local_table", localTable,
			)
			return nil
		}
	}
	return info.SortKeys
}

func withColumnDescriptions(columns []models.ColumnInfo, extColumns []ExtendedColumnInfo) []models.ColumnInfo {
	if len(columns) == 0 || len(extColumns) == 0 {
		return columns
	}

	commentsByName := make(map[string]string, len(extColumns))
	for _, col := range extColumns {
		if col.Comment != "" {
			commentsByName[col.Name] = col.Comment
		}
	}

	if len(commentsByName) == 0 {
		return columns
	}

	for i := range columns {
		columns[i].Description = commentsByName[columns[i].Name]
	}
	return columns
}

// parseEngineParams extracts parameters from engine constructor string.
func parseEngineParams(engineFull string) []string {
	start := strings.Index(engineFull, "(")
	if start == -1 {
		return nil
	}

	end := findMatchingParen(engineFull, start)
	if end == -1 || start >= end {
		return nil
	}

	return splitEngineParams(engineFull[start+1 : end])
}

func findMatchingParen(s string, start int) int {
	parenCount := 0
	for i := start; i < len(s); i++ {
		switch s[i] {
		case '(':
			parenCount++
		case ')':
			parenCount--
			if parenCount == 0 {
				return i
			}
		}
	}
	return -1
}

func splitEngineParams(paramsStr string) []string {
	params := make([]string, 0)
	var currentParam strings.Builder
	inQuote := false
	nestedLevel := 0

	for _, char := range paramsStr {
		switch {
		case char == '\'':
			inQuote = !inQuote
			currentParam.WriteRune(char)
		case char == '(' && !inQuote:
			nestedLevel++
			currentParam.WriteRune(char)
		case char == ')' && !inQuote:
			nestedLevel--
			currentParam.WriteRune(char)
		case char == ',' && !inQuote && nestedLevel == 0:
			params = append(params, stripQuotes(strings.TrimSpace(currentParam.String())))
			currentParam.Reset()
		default:
			currentParam.WriteRune(char)
		}
	}

	if currentParam.Len() > 0 {
		params = append(params, stripQuotes(strings.TrimSpace(currentParam.String())))
	}

	return params
}

func stripQuotes(s string) string {
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

// ParseSortKeys splits a sorting key into its elements: a column name, or
// the expression text, so a function name is not mistaken for a column.
func ParseSortKeys(sortingKey string) []string {
	if sortingKey == "" {
		return nil
	}

	// Basic handling: remove tuple() if present.
	trimmedKey := strings.TrimSpace(sortingKey)
	if strings.HasPrefix(trimmedKey, "tuple(") && strings.HasSuffix(trimmedKey, ")") {
		trimmedKey = trimmedKey[6 : len(trimmedKey)-1]
	} else if strings.HasPrefix(trimmedKey, "(") && strings.HasSuffix(trimmedKey, ")") {
		// Handle cases like ORDER BY (col1, col2)
		trimmedKey = trimmedKey[1 : len(trimmedKey)-1]
	}

	if strings.TrimSpace(trimmedKey) == "" {
		return nil
	}
	statements, err := clickhouseparser.NewParser("SELECT " + trimmedKey).ParseStmts()
	if err != nil || len(statements) != 1 {
		return nil
	}
	selection, ok := statements[0].(*clickhouseparser.SelectQuery)
	if !ok {
		return nil
	}
	keys := make([]string, 0, len(selection.SelectItems))
	for _, item := range selection.SelectItems {
		if ident, ok := item.Expr.(*clickhouseparser.Ident); ok {
			keys = append(keys, ident.Name)
		} else {
			formatter := clickhouseparser.NewFormatter()
			formatter.WriteExpr(item.Expr)
			keys = append(keys, formatter.String())
		}
	}

	return keys
}
