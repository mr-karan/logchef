package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/internal/datasource"
	"github.com/mr-karan/logchef/pkg/models"
)

// planningQueryProvider compiles LogchefQL to `*` with the fields that
// fieldsUsed names, and starts a windowed search with a plan event.
type planningQueryProvider struct {
	auditQueryProvider
	fieldsUsed []string
}

func (p *planningQueryProvider) CompileLogchefQL(context.Context, *models.Source, datasource.LogchefQLCompileRequest) (*datasource.CompiledLogchefQL, error) {
	return &datasource.CompiledLogchefQL{Language: models.QueryLanguageLogsQL, Valid: true, Query: "*", FilterOnly: "*", FieldsUsed: p.fieldsUsed}, nil
}

func (p *planningQueryProvider) StreamWindowedQuery(ctx context.Context, s *models.Source, plan *datasource.WindowedPlan, emit func(datasource.WindowedEvent) error) error {
	if err := emit(datasource.WindowedEvent{Type: datasource.WindowPlan, Windows: []datasource.SearchWindow{{Index: 0}}}); err != nil {
		return err
	}
	return p.auditQueryProvider.StreamWindowedQuery(ctx, s, plan, emit)
}

// planEvent returns the data of the plan event in a windowed search response.
func planEvent(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "event: plan\ndata: ")
	if !ok {
		t.Fatalf("no plan event in %q", body)
	}
	data, _, _ := strings.Cut(rest, "\n")
	return data
}

// A windowed LogchefQL search compiles in the request, so its plan event
// carries the fields the query compares, as the LogchefQL query endpoint
// does. A LogsQL search compiles nothing and carries none.
func TestWindowedPlanCarriesLogchefQLFieldsUsed(t *testing.T) {
	t.Parallel()
	provider := &planningQueryProvider{
		auditQueryProvider: auditQueryProvider{succeedingQueryProvider: succeedingQueryProvider{sourceType: models.SourceTypeVictoriaLogs}},
		fieldsUsed:         []string{"http", "level"},
	}
	e := newQueryAuditEnvWith(t, provider)
	timeRange := `"start_time":"2026-09-01T00:00:00Z","end_time":"2026-09-01T01:00:00Z","timezone":"UTC"`

	resp := e.do(http.MethodPost, e.base+"/logs/windowed", fmt.Sprintf(`{"query_language":"logchefql","query_text":"\"http.status\"=500 and level=\"error\"","limit":50,%s}`, timeRange), e.cookie)
	wantStatus(t, resp, http.StatusOK)
	if got := planEvent(t, string(resp.body)); !strings.Contains(got, `"fields_used":["http","level"]`) {
		t.Errorf("plan event %s, want fields_used [http level]", got)
	}

	resp = e.do(http.MethodPost, e.base+"/logs/windowed", fmt.Sprintf(`{"query_language":"logsql","query_text":"level:error","limit":50,%s}`, timeRange), e.cookie)
	wantStatus(t, resp, http.StatusOK)
	if got := planEvent(t, string(resp.body)); strings.Contains(got, "fields_used") {
		t.Errorf("plan event %s, want no fields_used for LogsQL", got)
	}
}
