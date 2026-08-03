package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
)

func corsServer(t *testing.T, origins []string) *echo.Echo {
	t.Helper()
	e, _ := newServer(t)
	e.Use(httpx.CORS(origins))
	e.GET("/v1/universe", func(c echo.Context) error { return c.NoContent(http.StatusOK) })
	return e
}

func preflight(e *echo.Echo, origin string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodOptions, "/v1/universe", nil)
	request.Header.Set(echo.HeaderOrigin, origin)
	request.Header.Set(echo.HeaderAccessControlRequestMethod, http.MethodGet)
	request.Header.Set(echo.HeaderAccessControlRequestHeaders, "authorization")
	return do(e, request)
}

func TestConfiguredOriginIsAllowedWithTheAuthorizationHeader(t *testing.T) {
	e := corsServer(t, []string{"https://app.example.com"})

	recorder := preflight(e, "https://app.example.com")

	if got := recorder.Header().Get(echo.HeaderAccessControlAllowOrigin); got != "https://app.example.com" {
		t.Fatalf("allow-origin = %q, want the configured origin", got)
	}
	if headers := recorder.Header().Get(echo.HeaderAccessControlAllowHeaders); headers == "" {
		t.Fatal("the preflight allowed no request headers")
	}
}

// An unknown origin must not get permissive headers back: the browser is the only thing
// enforcing this, and a returned wildcard is what turns a session token into a cross-site
// read of the user's data.
func TestUnknownOriginGetsNoPermissiveHeaders(t *testing.T) {
	e := corsServer(t, []string{"https://app.example.com"})

	recorder := preflight(e, "https://evil.example.com")

	if got := recorder.Header().Get(echo.HeaderAccessControlAllowOrigin); got != "" {
		t.Errorf("allow-origin = %q for an unconfigured origin, want empty", got)
	}
}

func TestNoConfiguredOriginsRefusesEveryOrigin(t *testing.T) {
	e := corsServer(t, nil)

	recorder := preflight(e, "https://app.example.com")

	if got := recorder.Header().Get(echo.HeaderAccessControlAllowOrigin); got != "" {
		t.Errorf("allow-origin = %q with no origins configured, want empty", got)
	}
}
