package clienterrors_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"net/http"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v3"
	josejwt "github.com/go-jose/go-jose/v3/jwt"
	"github.com/labstack/echo/v4"

	"github.com/musashi0x/trade-for-life/apps/api/internal/clienterrors"
)

// The issuer has to look like a Clerk instance: the SDK validates its shape, and a token
// that fails that check never reaches the part these tests are about.
const (
	testIssuer       = "https://clerk.test.accounts.dev"
	testAuthorizedID = "https://app.example.com"
	testSubject      = "user_2abcDEF"
)

// signer stands in for Clerk's signing key. Pinning the public key into the middleware is
// what lets these run offline against no live instance.
type signer struct {
	private *rsa.PrivateKey
	der     []byte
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
	return &signer{private: private, der: der}
}

// key renders the public key the way Clerk's dashboard presents it — base64 with the PEM
// armour stripped — so the middleware's own re-armouring is exercised rather than bypassed.
func (s *signer) key() string {
	return base64.StdEncoding.EncodeToString(s.der)
}

func (s *signer) sign(t *testing.T, party string, expiresAt time.Time) string {
	t.Helper()

	issued := time.Now().Add(-time.Minute)
	payload := map[string]any{
		"iss": testIssuer,
		"sub": testSubject,
		"iat": issued.Unix(),
		"nbf": issued.Unix(),
		"exp": expiresAt.Unix(),
		"sid": "sess_test",
		"azp": party,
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

func (h *harness) postWithToken(t *testing.T, body, token string) int {
	t.Helper()

	request := newReportRequest(body)
	if token != "" {
		request.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	}
	return h.serve(request).Code
}

func newIdentityHarness(t *testing.T, key string) *harness {
	t.Helper()

	return newHarness(t, clienterrors.Options{
		Auth: &clienterrors.AuthOptions{
			AuthorizedParties: []string{testAuthorizedID},
			JSONWebKey:        key,
		},
	}, "")
}

func TestVerifiedTokenAttributesTheReport(t *testing.T) {
	s := newSigner(t)
	h := newIdentityHarness(t, s.key())

	token := s.sign(t, testAuthorizedID, time.Now().Add(time.Hour))
	if code := h.postWithToken(t, `{"message":"boom"}`, token); code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202 (%s)", code, h.logs.String())
	}
	if account := h.only(t)["account_id"]; account != testSubject {
		t.Errorf("account_id = %v, want the token's subject", account)
	}
}

// The endpoint stays public whatever the Authorization header holds. A session that expired
// while the tab was open, or a header a proxy mangled, is exactly the condition that
// produces the errors worth having — rejecting it would drop the report to enforce an
// identity the endpoint does not need.
func TestUnusableTokensStillRecordTheReportAnonymously(t *testing.T) {
	s := newSigner(t)
	other := newSigner(t)

	cases := map[string]string{
		"no token":      "",
		"not a jwt":     "not-a-token",
		"expired":       s.sign(t, testAuthorizedID, time.Now().Add(-time.Hour)),
		"wrong key":     other.sign(t, testAuthorizedID, time.Now().Add(time.Hour)),
		"another party": s.sign(t, "https://attacker.example.com", time.Now().Add(time.Hour)),
	}

	for name, token := range cases {
		t.Run(name, func(t *testing.T) {
			h := newIdentityHarness(t, s.key())

			if code := h.postWithToken(t, `{"message":"boom"}`, token); code != http.StatusAccepted {
				t.Fatalf("status = %d, want 202 (%s)", code, h.logs.String())
			}
			record := h.only(t)
			if _, ok := record["account_id"]; ok {
				t.Errorf("account_id = %v; an unverified token attributed the report",
					record["account_id"])
			}
			if record["client_message"] != "boom" {
				t.Error("the report was not recorded")
			}
		})
	}
}
