package auth_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	josejwt "github.com/go-jose/go-jose/v3/jwt"
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/auth"
	"github.com/musashi0x/trade-for-life/apps/api/internal/httpx"
	"github.com/musashi0x/trade-for-life/apps/api/internal/logging"
)

// The issuer has to look like a Clerk instance: the SDK validates its shape, and a token
// that fails that check never reaches the parts these tests are about.
const (
	testIssuer         = "https://clerk.test.accounts.dev"
	testAuthorizedID   = "https://app.example.com"
	testUnauthorizedID = "https://attacker.example.com"
	testSubject        = "user_2abcDEF"
)

// signer holds a keypair the tests sign with, standing in for Clerk's signing key. Pinning
// the public key into the middleware is what lets every one of these run offline.
type signer struct {
	private *rsa.PrivateKey
	pem     string
}

func newSigner(t *testing.T) *signer {
	t.Helper()

	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}
	encoded := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})

	return &signer{private: private, pem: string(encoded)}
}

type tokenClaims struct {
	Subject         string
	AuthorizedParty string
	Issuer          string
	ExpiresAt       time.Time
	IssuedAt        time.Time
}

func (s *signer) sign(t *testing.T, claims tokenClaims) string {
	t.Helper()

	if claims.Issuer == "" {
		claims.Issuer = testIssuer
	}
	if claims.IssuedAt.IsZero() {
		claims.IssuedAt = time.Now().Add(-time.Minute)
	}
	if claims.ExpiresAt.IsZero() {
		claims.ExpiresAt = time.Now().Add(time.Hour)
	}

	payload := map[string]any{
		"iss": claims.Issuer,
		"sub": claims.Subject,
		"iat": claims.IssuedAt.Unix(),
		"nbf": claims.IssuedAt.Unix(),
		"exp": claims.ExpiresAt.Unix(),
		"sid": "sess_test",
	}
	if claims.AuthorizedParty != "" {
		payload["azp"] = claims.AuthorizedParty
	}

	joseSigner, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: s.private},
		(&jose.SignerOptions{}).WithType("JWT"),
	)
	if err != nil {
		t.Fatalf("build signer: %v", err)
	}

	token, err := josejwt.Signed(joseSigner).Claims(payload).CompactSerialize()
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	return token
}

// bearerFor strips the PEM armour the way Clerk's dashboard presents the key, so the
// middleware's own re-armouring is exercised rather than bypassed.
func (s *signer) singleLineKey() string {
	block, _ := pem.Decode([]byte(s.pem))
	return base64.StdEncoding.EncodeToString(block.Bytes)
}

type harness struct {
	echo *echo.Echo
	logs *bytes.Buffer
}

// newHarness mounts one authenticated route that echoes the owner the middleware derived.
func newHarness(t *testing.T, key string, parties ...string) *harness {
	t.Helper()

	var logs bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelDebug, Writer: &logs,
	})

	e := httpx.NewEcho(logger)
	group := httpx.V1(e)
	group.Use(auth.Middleware(auth.Options{
		AuthorizedParties: parties,
		Logger:            logger,
		JSONWebKey:        key,
	}))
	group.GET("/me", func(c echo.Context) error {
		owner, err := auth.Owner(c)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, map[string]string{"owner": owner})
	})

	return &harness{echo: e, logs: &logs}
}

func (h *harness) get(token string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, "/v1/me", nil)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	h.echo.ServeHTTP(recorder, request)
	return recorder
}

func decodeError(t *testing.T, recorder *httptest.ResponseRecorder) httpx.ErrorResponse {
	t.Helper()
	var body httpx.ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not the error envelope: %v (%s)", err, recorder.Body.String())
	}
	return body
}

func TestValidTokenIsAcceptedAndOwnerComesFromTheSubject(t *testing.T) {
	signer := newSigner(t)
	h := newHarness(t, signer.singleLineKey(), testAuthorizedID)

	recorder := h.get(signer.sign(t, tokenClaims{
		Subject: testSubject, AuthorizedParty: testAuthorizedID,
	}))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["owner"] != testSubject {
		t.Errorf("owner = %q, want %q", body["owner"], testSubject)
	}
}

// Every rejection answers the same way. Distinguishing "expired" from "wrong party" in the
// response tells an attacker which of their guesses was closer.
func TestEveryRejectionIsAUniform401Envelope(t *testing.T) {
	signer := newSigner(t)
	other := newSigner(t)

	cases := map[string]string{
		"missing":      "",
		"malformed":    "not-a-jwt",
		"wrong-key":    other.sign(t, tokenClaims{Subject: testSubject, AuthorizedParty: testAuthorizedID}),
		"expired":      signer.sign(t, tokenClaims{Subject: testSubject, AuthorizedParty: testAuthorizedID, IssuedAt: time.Now().Add(-2 * time.Hour), ExpiresAt: time.Now().Add(-time.Hour)}),
		"wrong-party":  signer.sign(t, tokenClaims{Subject: testSubject, AuthorizedParty: testUnauthorizedID}),
		"wrong-issuer": signer.sign(t, tokenClaims{Subject: testSubject, AuthorizedParty: testAuthorizedID, Issuer: "https://issuer.attacker.example"}),
		"no-subject":   signer.sign(t, tokenClaims{AuthorizedParty: testAuthorizedID}),
	}

	for name, token := range cases {
		h := newHarness(t, signer.singleLineKey(), testAuthorizedID)
		recorder := h.get(token)

		if recorder.Code != http.StatusUnauthorized {
			t.Errorf("%s: status = %d, want 401 (%s)", name, recorder.Code, recorder.Body.String())
			continue
		}

		body := decodeError(t, recorder)
		if body.Error.Code != httpx.CodeUnauthorized {
			t.Errorf("%s: code = %q, want %q", name, body.Error.Code, httpx.CodeUnauthorized)
		}
		// The message must not name which check failed.
		if body.Error.Message != "a valid session token is required" {
			t.Errorf("%s: message = %q, which discloses the failing check",
				name, body.Error.Message)
		}
	}
}

// A token minted for a different Clerk application is a perfectly valid token. Without the
// allowlist it would be accepted here, which is exactly the replay this check exists for.
func TestTokenForAnotherPartyIsRejectedAndLogged(t *testing.T) {
	signer := newSigner(t)
	h := newHarness(t, signer.singleLineKey(), testAuthorizedID)

	recorder := h.get(signer.sign(t, tokenClaims{
		Subject: testSubject, AuthorizedParty: testUnauthorizedID,
	}))

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}

	var found bool
	decoder := json.NewDecoder(bytes.NewReader(h.logs.Bytes()))
	for decoder.More() {
		var line map[string]any
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("decode log line: %v", err)
		}
		if line["msg"] != "rejected a token minted for an unauthorized party" {
			continue
		}
		found = true
		if line["authorized_party"] != testUnauthorizedID {
			t.Errorf("logged party = %v, want %q", line["authorized_party"], testUnauthorizedID)
		}
		if line["level"] != "WARN" {
			t.Errorf("level = %v, want WARN", line["level"])
		}
	}
	if !found {
		t.Error("the rejected party value was not logged")
	}
}

// The owner key is the verified subject and nothing else. A request that could name its own
// account would be an authorization bypass wearing the shape of a feature.
func TestIdentityInTheRequestIsIgnored(t *testing.T) {
	signer := newSigner(t)
	h := newHarness(t, signer.singleLineKey(), testAuthorizedID)
	token := signer.sign(t, tokenClaims{Subject: testSubject, AuthorizedParty: testAuthorizedID})

	// Every channel a caller controls, all naming a different account.
	request := httptest.NewRequest(http.MethodGet,
		"/v1/me?clerk_user_id=user_victim&userId=user_victim&sub=user_victim", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Clerk-User-Id", "user_victim")
	request.Header.Set("X-User-Id", "user_victim")

	recorder := httptest.NewRecorder()
	h.echo.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", recorder.Code, recorder.Body.String())
	}

	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body["owner"] != testSubject {
		t.Errorf("owner = %q, want %q — a caller-supplied identity was honoured",
			body["owner"], testSubject)
	}
}

// With no allowlist configured the party check does not run, so a deployment that forgets
// the variable must not silently accept tokens from any application without saying so.
func TestNoConfiguredPartiesStillVerifiesTheToken(t *testing.T) {
	signer := newSigner(t)
	other := newSigner(t)
	h := newHarness(t, signer.singleLineKey())

	if recorder := h.get(other.sign(t, tokenClaims{Subject: testSubject})); recorder.Code != http.StatusUnauthorized {
		t.Errorf("a token signed with an unknown key returned %d, want 401", recorder.Code)
	}
	if recorder := h.get(signer.sign(t, tokenClaims{Subject: testSubject})); recorder.Code != http.StatusOK {
		t.Errorf("a correctly signed token returned %d, want 200", recorder.Code)
	}
}

// An authenticated handler must never fall back to an empty owner: every account's rows
// would be scoped to it.
func TestOwnerFailsOutsideTheAuthenticatedGroup(t *testing.T) {
	logger := logging.New(logging.Options{
		Service: "test", Level: slog.LevelDebug, Writer: &bytes.Buffer{},
	})
	e := httpx.NewEcho(logger)
	httpx.V1(e).GET("/unprotected", func(c echo.Context) error {
		owner, err := auth.Owner(c)
		if err != nil {
			return err
		}
		return c.JSON(http.StatusOK, map[string]string{"owner": owner})
	})

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/unprotected", nil))

	if recorder.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", recorder.Code)
	}
}
