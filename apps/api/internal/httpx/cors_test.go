package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
	return preflightMethod(e, origin, http.MethodGet)
}

func preflightMethod(e *echo.Echo, origin, method string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodOptions, "/v1/universe", nil)
	request.Header.Set(echo.HeaderOrigin, origin)
	request.Header.Set(echo.HeaderAccessControlRequestMethod, method)
	request.Header.Set(echo.HeaderAccessControlRequestHeaders, "authorization")
	return do(e, request)
}

// Every method any endpoint uses has to be allowed. A missing one fails only in a browser —
// curl and the Go tests never send a preflight — so it survives every other check. PUT was
// missing here until a real browser refused every watchlist and settings write.
func TestEveryMethodTheAPIUsesIsAllowed(t *testing.T) {
	e := corsServer(t, []string{"https://app.example.com"})

	for _, method := range []string{
		http.MethodGet, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete,
	} {
		recorder := preflightMethod(e, "https://app.example.com", method)
		allowed := recorder.Header().Get(echo.HeaderAccessControlAllowMethods)
		if !strings.Contains(allowed, method) {
			t.Errorf("%s is not in the allowed methods (%q)", method, allowed)
		}
	}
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
