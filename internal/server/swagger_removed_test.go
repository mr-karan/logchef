package server

import (
	"strings"
	"testing"
)

func TestNoSwaggerRouteRegistered(t *testing.T) {
	s := newAuthzTestServer(t)
	for _, route := range s.app.GetRoutes() {
		if strings.HasPrefix(route.Path, "/swagger") {
			t.Errorf("unexpected swagger route registered: %s %s", route.Method, route.Path)
		}
	}
}
