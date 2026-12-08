package server

import (
	"net/http"
	"time"

	"github.com/gofiber/fiber/v3"
)

// testRequestTimeout bounds one in-memory request. Fiber's default of one
// second fails requests that are only slow because the host is loaded, as it
// is under -race with every package's tests in parallel.
const testRequestTimeout = 30 * time.Second

// doTest sends req through app with testRequestTimeout.
func doTest(app *fiber.App, req *http.Request) (*http.Response, error) {
	return app.Test(req, fiber.TestConfig{Timeout: testRequestTimeout, FailOnTimeout: true})
}
