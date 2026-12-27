package core

import (
	"context"
	"errors"

	"github.com/mr-karan/logchef/internal/core/access"
	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/internal/logchefql"
	"github.com/mr-karan/logchef/pkg/models"
)

func QueryLogs(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, params datasource.QueryRequest) (*models.QueryResult, error) {
	result, err := ds.QueryLogs(ctx, src.SourceID(), params)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return result, nil
}

// QueryLogsForSource is QueryLogs with source, the loaded row of src.
func QueryLogsForSource(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, source *models.Source, params datasource.QueryRequest) (*models.QueryResult, error) {
	if source.ID != src.SourceID() {
		return nil, ErrSourceNotFound
	}
	result, err := ds.QueryLogsForSource(ctx, source, params)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrSourceNotFound
	}
	return result, err
}

func GetSourceSchema(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource) ([]models.ColumnInfo, error) {
	schema, err := ds.GetSourceSchema(ctx, src.SourceID())
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return schema, nil
}

type HistogramParams = datasource.HistogramRequest
type HistogramResponse = datasource.HistogramResult

func GetHistogramData(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, params HistogramParams) (*HistogramResponse, error) {
	result, err := ds.Histogram(ctx, src.SourceID(), params)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return result, nil
}

// GetHistogramDataForSource is GetHistogramData with source, the loaded row of src.
func GetHistogramDataForSource(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, source *models.Source, params HistogramParams) (*HistogramResponse, error) {
	if source.ID != src.SourceID() {
		return nil, ErrSourceNotFound
	}
	result, err := ds.HistogramForSource(ctx, source, params)
	if errors.Is(err, models.ErrNotFound) {
		return nil, ErrSourceNotFound
	}
	return result, err
}

type FieldValuesParams = datasource.FieldValuesRequest
type FieldValuesResult = datasource.FieldValuesResult
type AllFieldValuesParams = datasource.AllFieldValuesRequest
type AllFieldValuesResult = datasource.AllFieldValuesResult

// fieldValuesFilter is the part of a LogchefQL query that field values read:
// the sidebar stays open on an aggregated query, and its values come from
// the logs that the filter in front of the pipe matches.
func fieldValuesFilter(language models.QueryLanguage, query string) (*logchefql.FieldFilter, error) {
	if models.NormalizeQueryLanguage(language) != models.QueryLanguageLogchefQL {
		return nil, nil
	}
	filter, perr := logchefql.ParseFieldFilter(query)
	if perr != nil {
		return nil, &QueryRequestError{Message: "invalid filter: " + perr.Message}
	}
	return filter, nil
}

func GetFieldValues(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, params FieldValuesParams) (*FieldValuesResult, error) {
	if _, err := ValidateTimezone(params.Timezone); err != nil {
		return nil, err
	}
	filter, err := fieldValuesFilter(params.Language, params.QueryText)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		params.QueryText, params.ParsedFilter = filter.Text(), filter
	}
	result, err := ds.GetFieldValues(ctx, src.SourceID(), params)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return result, nil
}

func GetAllFieldValues(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, params AllFieldValuesParams) (AllFieldValuesResult, error) {
	if _, err := ValidateTimezone(params.Timezone); err != nil {
		return nil, err
	}
	filter, err := fieldValuesFilter(params.Language, params.QueryText)
	if err != nil {
		return nil, err
	}
	if filter != nil {
		params.QueryText, params.ParsedFilter = filter.Text(), filter
	}
	result, err := ds.GetAllFieldValues(ctx, src.SourceID(), params)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return result, nil
}

// --- Log Context Functions ---

// LogContextParams defines parameters for the log context query.
type LogContextParams = datasource.LogContextRequest

// LogContextResponse structures the response for log context data.
type LogContextResponse = models.LogContextResponse

// GetLogContext retrieves surrounding logs around a specific timestamp for
// contextual analysis (grep -C for logs). Sources whose provider does not
// support log context report datasource.ErrOperationNotSupported.
func GetLogContext(ctx context.Context, ds *datasource.Service, src access.AuthorizedSource, params LogContextParams) (*LogContextResponse, error) {
	result, err := ds.GetLogContext(ctx, src.SourceID(), params)
	if err != nil {
		if errors.Is(err, models.ErrNotFound) {
			return nil, ErrSourceNotFound
		}
		return nil, err
	}
	return result, nil
}
