package core

import (
	"os"
	"strings"
	"testing"

	"github.com/mr-karan/logchef/pkg/models"
)

// A language the frontend ships must be one the server accepts as a
// preference, or the user who picks it cannot save the choice. A new catalog
// needs a LocalePreference constant and a case in isValidLocalePreference.
func TestEveryFrontendCatalogIsAValidLocalePreference(t *testing.T) {
	entries, err := os.ReadDir("../../frontend/src/i18n/locales")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) == 0 {
		t.Fatal("no catalogs found")
	}
	for _, entry := range entries {
		code, isCatalog := strings.CutSuffix(entry.Name(), ".json")
		if isCatalog && !isValidLocalePreference(models.LocalePreference(code)) {
			t.Errorf("frontend/src/i18n/locales/%s has no LocalePreference: add one in pkg/models/preferences.go and to isValidLocalePreference", entry.Name())
		}
	}
}
