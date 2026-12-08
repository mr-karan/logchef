package datasource

import "github.com/mr-karan/logchef/pkg/models"

// SetCommittedHook makes s run hook after each source write commits and
// before its provider change, so a test can pause publication there.
func SetCommittedHook(s *Service, hook func(models.SourceID)) {
	s.committed = hook
}
