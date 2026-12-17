package datasource

import (
	"time"

	"github.com/mr-karan/logchef/internal/logchefql"
	"github.com/mr-karan/logchef/pkg/models"
)

type FieldValueInfo struct {
	Value string `json:"value"`
	Count int64  `json:"count"`
}

type FieldValuesResult struct {
	FieldName        string           `json:"field_name"`
	FieldType        string           `json:"field_type"`
	IsLowCardinality bool             `json:"is_low_cardinality"`
	Values           []FieldValueInfo `json:"values"`
	TotalDistinct    int64            `json:"total_distinct"`
	// Error says why a field of GetAllFieldValues was not read, such as a
	// timeout. Values is then empty and does not mean the field has none.
	Error string `json:"error,omitempty"`
}

type FieldValuesRequest struct {
	FieldName      string
	FieldType      string
	Language       models.QueryLanguage
	TimestampField string
	StartTime      time.Time
	EndTime        time.Time
	Timezone       string
	Limit          int
	Timeout        *int
	QueryText      string
	ParsedFilter   *logchefql.FieldFilter
}

type AllFieldValuesRequest struct {
	Language       models.QueryLanguage
	TimestampField string
	StartTime      time.Time
	EndTime        time.Time
	Timezone       string
	Limit          int
	Timeout        *int
	QueryText      string
	ParsedFilter   *logchefql.FieldFilter
}

type AllFieldValuesResult map[string]*FieldValuesResult
