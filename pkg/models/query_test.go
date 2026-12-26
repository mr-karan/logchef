package models

import (
	"strconv"
	"strings"
	"testing"
)

func TestValidateQueryTimeoutNamesTheRealLimit(t *testing.T) {
	limit := MaxQueryTimeoutSeconds
	if err := ValidateQueryTimeout(&limit); err != nil {
		t.Fatalf("the limit itself is refused: %v", err)
	}
	over := limit + 1
	err := ValidateQueryTimeout(&over)
	if err == nil || !strings.Contains(err.Error(), " "+strconv.Itoa(limit)+" seconds") {
		t.Fatalf("error = %v, want one that names %d seconds", err, limit)
	}
}
