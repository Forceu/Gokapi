package oauth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/forceu/gokapi/internal/configuration"
	"github.com/forceu/gokapi/internal/helper"
	"github.com/forceu/gokapi/internal/models"
	"github.com/forceu/gokapi/internal/test"
	"github.com/forceu/gokapi/internal/test/testconfiguration"
	"golang.org/x/oauth2"
)

const testVerifier = "test-verifier"

func TestMain(m *testing.M) {
	testconfiguration.Create(false)
	configuration.Load()
	configuration.ConnectDatabase()
	exitVal := m.Run()
	testconfiguration.Delete()
	os.Exit(exitVal)
}

// mockOIDCServer is a self-contained fake OIDC provider.
// It serves the discovery document, JWKS, token, and userinfo endpoints.
type mockOIDCServer struct {
	server      *httptest.Server
	privateKey  *rsa.PrivateKey
	userEmail   string
	userSubject string
	tokenValid  bool

	// Guarded by mu, as the server runs in its own goroutine
	mu                 sync.Mutex
	endSessionEndpoint string // advertised in the discovery document if not empty
	expectedChallenge  string // if set, the token endpoint validates the PKCE verifier against it
	tokenRequests      int    // all requests reaching the token endpoint
	successfulTokens   int    // requests that were answered with a token
	lastCodeVerifier   string
}

func newMockOIDCServer() *mockOIDCServer {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic("failed to generate RSA key: " + err.Error())
	}
	m := &mockOIDCServer{
		privateKey:  key,
		userEmail:   "testuser@example.com",
		userSubject: "test-subject-123",
		tokenValid:  true,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", m.handleDiscovery)
	mux.HandleFunc("/jwks", m.handleJWKS)
	mux.HandleFunc("/token", m.handleToken)
	mux.HandleFunc("/userinfo", m.handleUserinfo)
	m.server = httptest.NewServer(mux)
	return m
}

func (m *mockOIDCServer) URL() string { return m.server.URL }
func (m *mockOIDCServer) Close()      { m.server.Close() }

func (m *mockOIDCServer) setEndSessionEndpoint(endpoint string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.endSessionEndpoint = endpoint
}

func (m *mockOIDCServer) setExpectedChallenge(challenge string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.expectedChallenge = challenge
}

// TokenRequestCount returns how many requests reached the token endpoint.
func (m *mockOIDCServer) TokenRequestCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokenRequests
}

// SuccessfulTokenCount returns how many token requests were answered with a token.
func (m *mockOIDCServer) SuccessfulTokenCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.successfulTokens
}

// LastCodeVerifier returns the code_verifier received by the last token request.
func (m *mockOIDCServer) LastCodeVerifier() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastCodeVerifier
}

func (m *mockOIDCServer) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	base := m.server.URL
	doc := map[string]any{
		"issuer":                 base,
		"authorization_endpoint": base + "/auth",
		"token_endpoint":         base + "/token",
		"jwks_uri":               base + "/jwks",
		"userinfo_endpoint":      base + "/userinfo",
	}
	m.mu.Lock()
	endSession := m.endSessionEndpoint
	m.mu.Unlock()
	if endSession != "" {
		doc["end_session_endpoint"] = endSession
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

func (m *mockOIDCServer) handleJWKS(w http.ResponseWriter, r *http.Request) {
	pub := m.privateKey.Public().(*rsa.PublicKey)
	n := base64.RawURLEncoding.EncodeToString(pub.N.Bytes())
	e := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())
	jwks := map[string]any{
		"keys": []map[string]any{{
			"kty": "RSA",
			"use": "sig",
			"alg": "RS256",
			"kid": "test-key",
			"n":   n,
			"e":   e,
		}},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(jwks)
}

func (m *mockOIDCServer) handleToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	verifier := r.PostForm.Get("code_verifier")

	m.mu.Lock()
	m.tokenRequests++
	m.lastCodeVerifier = verifier
	expectedChallenge := m.expectedChallenge
	m.mu.Unlock()

	if !m.tokenValid {
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	}
	// A PKCE-enforcing provider rejects a code exchange without a verifier.
	// This makes the success tests fail if VerifierOption is ever dropped.
	if verifier == "" {
		http.Error(w, `{"error":"invalid_grant","error_description":"code_verifier missing"}`, http.StatusBadRequest)
		return
	}
	// If a challenge was registered, the verifier has to match it, like at a real provider
	if expectedChallenge != "" && oauth2.S256ChallengeFromVerifier(verifier) != expectedChallenge {
		http.Error(w, `{"error":"invalid_grant","error_description":"PKCE verification failed"}`, http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.successfulTokens++
	m.mu.Unlock()

	resp := map[string]any{
		"access_token": "mock-access-token",
		"token_type":   "Bearer",
		"expires_in":   3600,
		"id_token":     m.buildIDToken(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (m *mockOIDCServer) handleUserinfo(w http.ResponseWriter, r *http.Request) {
	info := map[string]any{
		"sub":   m.userSubject,
		"email": m.userEmail,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

// buildIDToken builds a minimal unsigned-style ID token. Since our tests
// don't verify the signature path (we rely on the userinfo endpoint), we
// use a simple base64-encoded JSON payload wrapped in a fake JWT envelope.
func (m *mockOIDCServer) buildIDToken() string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"test-key"}`))
	payload, _ := json.Marshal(map[string]any{
		"iss":   m.server.URL,
		"sub":   m.userSubject,
		"email": m.userEmail,
		"aud":   []string{"test-client"},
		"iat":   time.Now().Unix(),
		"exp":   time.Now().Add(time.Hour).Unix(),
	})
	return header + "." + base64.RawURLEncoding.EncodeToString(payload) + ".fakesig"
}

// initWithMock calls Init using the mock server's URL and wires up ctx/provider/config.
func initWithMock(m *mockOIDCServer) {
	var err error
	ctx = context.Background()
	provider, err = oidc.NewProvider(ctx, m.server.URL)
	if err != nil {
		panic("failed to init mock OIDC provider: " + err.Error())
	}
	logoutEndpoint = parseLogoutEndpoint(provider)
	config = oauth2.Config{
		ClientID:     "test-client",
		ClientSecret: "test-secret",
		Endpoint:     provider.Endpoint(),
		RedirectURL:  m.server.URL + "/oauth-callback",
		Scopes:       []string{oidc.ScopeOpenID, "email", "profile"},
	}
}

// newRequest builds a test request. If a state value is given, the cookie that
// belongs to that login attempt (holding the PKCE verifier) is attached, as a
// browser would send it after a regular login redirect.
func newRequest(reqURL, stateValue string) *http.Request {
	req := httptest.NewRequest("GET", reqURL, nil)
	if stateValue != "" {
		req.AddCookie(&http.Cookie{Name: getFlowCookieName(stateValue), Value: testVerifier})
	}
	return req
}

// findCookie returns the first cookie with the given name from the response.
func findCookie(rr *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rr.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// isCookieCleared reports whether the response expires the named cookie.
func isCookieCleared(rr *httptest.ResponseRecorder, name string) bool {
	c := findCookie(rr, name)
	return c != nil && c.Value == "" && c.MaxAge < 0
}

// parseAuthRedirect returns the query parameters of the authorization redirect and the
// cookie that was set for this login attempt (nil if there is none).
func parseAuthRedirect(t *testing.T, rr *httptest.ResponseRecorder) (url.Values, *http.Cookie) {
	t.Helper()
	location, err := url.Parse(rr.Header().Get("Location"))
	test.IsNil(t, err)
	query := location.Query()
	return query, findCookie(rr, getFlowCookieName(query.Get("state")))
}

// --- Init ---

func TestInit_WithoutGroupScope(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()

	credentials := models.AuthenticationConfig{
		OAuthProvider:     mock.URL(),
		OAuthClientId:     "my-client",
		OAuthClientSecret: "my-secret",
	}
	// Ensure no group scope is set in the global config
	configuration.Get().Authentication.OAuthGroupScope = ""

	Init(mock.URL()+"/", credentials)

	test.IsEqualBool(t, ctx != nil, true)
	test.IsEqualBool(t, provider != nil, true)
	test.IsEqualString(t, config.ClientID, "my-client")
	test.IsEqualString(t, config.ClientSecret, "my-secret")
	test.IsEqualString(t, config.RedirectURL, mock.URL()+"/oauth-callback")
	// Base scopes only: openid, profile, email
	test.IsEqualInt(t, len(config.Scopes), 3)
	test.IsEqualBool(t, containsString(strings.Join(config.Scopes, ","), oidc.ScopeOpenID), true)
	test.IsEqualBool(t, containsString(strings.Join(config.Scopes, ","), "profile"), true)
	test.IsEqualBool(t, containsString(strings.Join(config.Scopes, ","), "email"), true)
}

func TestInit_WithGroupScope(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()

	credentials := models.AuthenticationConfig{
		OAuthProvider:     mock.URL(),
		OAuthClientId:     "my-client",
		OAuthClientSecret: "my-secret",
	}
	configuration.Get().Authentication.OAuthGroupScope = "groups"
	defer func() { configuration.Get().Authentication.OAuthGroupScope = "" }()

	Init(mock.URL()+"/", credentials)

	// Group scope must be appended as a fourth scope
	test.IsEqualInt(t, len(config.Scopes), 4)
	test.IsEqualBool(t, containsString(strings.Join(config.Scopes, ","), "groups"), true)
}

func TestInit_ParsesLogoutEndpoint(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	mock.setEndSessionEndpoint(mock.URL() + "/logout")

	Init(mock.URL()+"/", models.AuthenticationConfig{
		OAuthProvider:     mock.URL(),
		OAuthClientId:     "my-client",
		OAuthClientSecret: "my-secret",
	})

	test.IsEqualString(t, logoutEndpoint, mock.URL()+"/logout")
}

func TestInit_WithoutLogoutEndpoint(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	logoutEndpoint = "stale-value"

	Init(mock.URL()+"/", models.AuthenticationConfig{
		OAuthProvider:     mock.URL(),
		OAuthClientId:     "my-client",
		OAuthClientSecret: "my-secret",
	})

	// The provider does not advertise an end_session_endpoint, so a previous value must not survive
	test.IsEqualString(t, logoutEndpoint, "")
}

// --- Cookies ---

func TestSetCallbackCookie(t *testing.T) {
	w, _ := test.GetRecorder("GET", "/", nil, nil, nil)
	setCallbackCookie(w, "test-key", "test-value")
	cookies := w.Result().Cookies()
	test.IsEqualInt(t, len(cookies), 1)
	test.IsEqualString(t, cookies[0].Name, "test-key")
	test.IsEqualString(t, cookies[0].Value, "test-value")
	test.IsEqualBool(t, cookies[0].HttpOnly, true)
	test.IsEqualBool(t, cookies[0].MaxAge > 0, true)
}

func TestClearCallbackCookie(t *testing.T) {
	rr := httptest.NewRecorder()
	clearCallbackCookie(rr, "test-key")
	cookies := rr.Result().Cookies()
	test.IsEqualInt(t, len(cookies), 1)
	test.IsEqualString(t, cookies[0].Name, "test-key")
	test.IsEqualString(t, cookies[0].Value, "")
	test.IsEqualBool(t, cookies[0].MaxAge < 0, true)
}

func TestGetFlowCookieName(t *testing.T) {
	name := getFlowCookieName("some-state")
	test.IsEqualBool(t, strings.HasPrefix(name, cookiePrefixOauth), true)
	// Characters that are not allowed in a cookie name (base64 padding, for example)
	test.IsEqualBool(t, strings.ContainsAny(name, "=/+ ;,\"\\"), false)

	// Deterministic, but different for every state
	test.IsEqualString(t, name, getFlowCookieName("some-state"))
	test.IsEqualBool(t, name != getFlowCookieName("other-state"), true)

	// net/http silently drops cookies with an invalid name, so make sure they are really sent
	for i := 0; i < 50; i++ {
		cookieName := getFlowCookieName(helper.GenerateRandomString(32))
		rr := httptest.NewRecorder()
		setCallbackCookie(rr, cookieName, "value")
		cookies := rr.Result().Cookies()
		test.IsEqualInt(t, len(cookies), 1)
		test.IsEqualString(t, cookies[0].Name, cookieName)
	}
}

// --- Login ---

func TestHandlerLogin(t *testing.T) {
	config.ClientID = "test-client"
	config.Endpoint.AuthURL = "https://example.com/auth"

	t.Run("Without consent", func(t *testing.T) {
		rr := httptest.NewRecorder()
		HandlerLogin(rr, httptest.NewRequest("GET", "/login", nil))

		test.IsEqualInt(t, rr.Code, http.StatusFound)
		location := rr.Header().Get("Location")
		test.IsNotEmpty(t, location)
		test.IsEqualBool(t, containsString(location, "prompt=none"), true)
		test.IsEqualBool(t, len(rr.Result().Cookies()) > 0, true)
	})

	t.Run("With consent", func(t *testing.T) {
		rr := httptest.NewRecorder()
		HandlerLogin(rr, httptest.NewRequest("GET", "/login?consent=true", nil))

		test.IsEqualInt(t, rr.Code, http.StatusFound)
		location := rr.Header().Get("Location")
		test.IsNotEmpty(t, location)
		test.IsEqualBool(t, containsString(location, "prompt=consent"), true)
		test.IsEqualBool(t, len(rr.Result().Cookies()) > 0, true)
	})
}

func TestHandlerLogin_SendsPKCEChallenge(t *testing.T) {
	config.ClientID = "test-client"
	config.Endpoint.AuthURL = "https://example.com/auth"

	rr := httptest.NewRecorder()
	HandlerLogin(rr, httptest.NewRequest("GET", "/login", nil))

	query, flowCookie := parseAuthRedirect(t, rr)
	test.IsEqualString(t, query.Get("code_challenge_method"), "S256")
	test.IsNotEmpty(t, query.Get("code_challenge"))
	test.IsNotEmpty(t, query.Get("state"))

	// There is exactly one cookie, named after the state and holding the verifier
	test.IsEqualInt(t, len(rr.Result().Cookies()), 1)
	test.IsEqualBool(t, flowCookie != nil, true)
	test.IsNotEmpty(t, flowCookie.Value)
	test.IsEqualBool(t, flowCookie.HttpOnly, true)

	// The challenge sent to the provider must be derived from the verifier stored in the cookie
	test.IsEqualString(t, query.Get("code_challenge"), oauth2.S256ChallengeFromVerifier(flowCookie.Value))
	// The verifier itself must never be part of the URL
	test.IsEqualBool(t, containsString(rr.Header().Get("Location"), flowCookie.Value), false)
}

func TestHandlerLogin_StateAndVerifierAreUniquePerLogin(t *testing.T) {
	config.ClientID = "test-client"
	config.Endpoint.AuthURL = "https://example.com/auth"

	rr1 := httptest.NewRecorder()
	HandlerLogin(rr1, httptest.NewRequest("GET", "/login", nil))
	rr2 := httptest.NewRecorder()
	HandlerLogin(rr2, httptest.NewRequest("GET", "/login", nil))

	query1, cookie1 := parseAuthRedirect(t, rr1)
	query2, cookie2 := parseAuthRedirect(t, rr2)
	test.IsEqualBool(t, cookie1 != nil && cookie2 != nil, true)
	test.IsEqualBool(t, query1.Get("state") != query2.Get("state"), true)
	test.IsEqualBool(t, cookie1.Name != cookie2.Name, true)
	test.IsEqualBool(t, cookie1.Value != cookie2.Value, true)
}

// --- Callback ---

func TestHandlerCallback_MissingStateParameter(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	rr := httptest.NewRecorder()
	HandlerCallback(rr, httptest.NewRequest("GET", "/oauth-callback?code=123", nil))

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	test.IsEqualInt(t, mock.TokenRequestCount(), 0)
}

func TestHandlerCallback_MissingFlowCookie(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	rr := httptest.NewRecorder()
	// No cookie at all, e.g. the login was started in another browser
	HandlerCallback(rr, httptest.NewRequest("GET", "/oauth-callback?state=some-state&code=123", nil))

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	test.IsEqualInt(t, mock.TokenRequestCount(), 0)
}

func TestHandlerCallback_StateMismatch(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	rr := httptest.NewRecorder()
	// The browser only knows the attempt "correct-state", but the callback carries a different state
	HandlerCallback(rr, newRequest("/oauth-callback?state=wrong-state&code=123", "correct-state"))

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	test.IsEqualInt(t, mock.TokenRequestCount(), 0)
	// The cookie of the other, still valid attempt must not be touched
	test.IsEqualBool(t, findCookie(rr, getFlowCookieName("correct-state")) == nil, true)
}

func TestHandlerCallback_EmptyFlowCookie(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	req := httptest.NewRequest("GET", "/oauth-callback?state=mystate&code=validcode", nil)
	req.AddCookie(&http.Cookie{Name: getFlowCookieName("mystate"), Value: ""})
	rr := httptest.NewRecorder()
	HandlerCallback(rr, req)

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	test.IsEqualInt(t, mock.TokenRequestCount(), 0)
}

func TestHandlerCallback_LoginRequired(t *testing.T) {
	for _, errCode := range []string{"login_required", "interaction_required"} {
		t.Run(errCode, func(t *testing.T) {
			config.Endpoint.AuthURL = "https://example.com/auth"
			rr := httptest.NewRecorder()
			reqURL := fmt.Sprintf("/oauth-callback?state=mystate&error=%s", errCode)
			HandlerCallback(rr, newRequest(reqURL, "mystate"))

			// Should re-initiate login with account selection (initLogin redirects with 302)
			test.IsEqualInt(t, rr.Code, http.StatusFound)
			test.IsEqualBool(t, containsString(rr.Header().Get("Location"), "prompt=select_account"), true)
		})
	}
}

func TestHandlerCallback_ConsentRequired(t *testing.T) {
	config.Endpoint.AuthURL = "https://example.com/auth"
	rr := httptest.NewRecorder()
	reqURL := "/oauth-callback?state=mystate&error=consent_required"
	HandlerCallback(rr, newRequest(reqURL, "mystate"))

	// Should re-initiate login with consent (initLogin redirects with 302)
	test.IsEqualInt(t, rr.Code, http.StatusFound)
	test.IsEqualBool(t, containsString(rr.Header().Get("Location"), "prompt=consent"), true)
}

func TestHandlerCallback_RetryStartsNewLoginAttempt(t *testing.T) {
	for _, errCode := range []string{"consent_required", "login_required", "interaction_required"} {
		t.Run(errCode, func(t *testing.T) {
			config.Endpoint.AuthURL = "https://example.com/auth"
			rr := httptest.NewRecorder()
			HandlerCallback(rr, newRequest("/oauth-callback?state=mystate&error="+errCode, "mystate"))

			// The old attempt is used up
			test.IsEqualBool(t, isCookieCleared(rr, getFlowCookieName("mystate")), true)

			// The restarted login has its own state, verifier and matching challenge
			query, newCookie := parseAuthRedirect(t, rr)
			test.IsEqualBool(t, query.Get("state") != "mystate", true)
			test.IsEqualBool(t, newCookie != nil, true)
			test.IsNotEmpty(t, newCookie.Value)
			test.IsEqualBool(t, newCookie.Value != testVerifier, true)
			test.IsEqualString(t, query.Get("code_challenge"), oauth2.S256ChallengeFromVerifier(newCookie.Value))
			test.IsEqualString(t, query.Get("code_challenge_method"), "S256")
		})
	}
}

func TestHandlerCallback_TokenExchangeFailure(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)
	mock.tokenValid = false

	rr := httptest.NewRecorder()
	HandlerCallback(rr, newRequest("/oauth-callback?state=mystate&code=badcode", "mystate"))

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	// The exchange must have been attempted (i.e. we did not bail out earlier).
	// With AuthStyleAutoDetect, the oauth2 library retries a failed request once
	// with the other client authentication style, so 1 or 2 requests are expected.
	test.IsEqualBool(t, mock.TokenRequestCount() >= 1, true)
	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 0)
	// A login attempt is single-use, even if the exchange fails
	test.IsEqualBool(t, isCookieCleared(rr, getFlowCookieName("mystate")), true)
}

func TestHandlerCallback_EmptyEmail(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)
	mock.userEmail = "" // userinfo will return empty email

	rr := httptest.NewRecorder()
	HandlerCallback(rr, newRequest("/oauth-callback?state=mystate&code=validcode", "mystate"))

	test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
	test.IsNotEmpty(t, rr.Header().Get("Location"))
	// Token exchange succeeded, so the failure must come from the empty email, not from PKCE
	test.IsEqualInt(t, mock.TokenRequestCount(), 1)
	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 1)
}

func TestHandlerCallback_Success(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	rr := httptest.NewRecorder()
	HandlerCallback(rr, newRequest("/oauth-callback?state=mystate&code=validcode", "mystate"))

	// Valid flow completes — should redirect somewhere (admin or error-auth depending on auth config)
	test.IsEqualBool(t, rr.Code == http.StatusTemporaryRedirect || rr.Code == http.StatusFound, true)
	test.IsNotEmpty(t, rr.Header().Get("Location"))

	// The PKCE verifier from the cookie must have been sent to the token endpoint
	test.IsEqualInt(t, mock.TokenRequestCount(), 1)
	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 1)
	test.IsEqualString(t, mock.LastCodeVerifier(), testVerifier)

	// The cookie of the login attempt must be expired after use
	test.IsEqualBool(t, isCookieCleared(rr, getFlowCookieName("mystate")), true)
}

// Two overlapping login attempts (e.g. two tabs) must not interfere with each other
func TestHandlerCallback_ConcurrentLoginAttempts(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	nameA := getFlowCookieName("state-a")
	nameB := getFlowCookieName("state-b")

	// The browser holds the cookies of both attempts. Tab A completes first
	reqA := httptest.NewRequest("GET", "/oauth-callback?state=state-a&code=code-a", nil)
	reqA.AddCookie(&http.Cookie{Name: nameA, Value: "verifier-a"})
	reqA.AddCookie(&http.Cookie{Name: nameB, Value: "verifier-b"})
	rrA := httptest.NewRecorder()
	HandlerCallback(rrA, reqA)

	test.IsEqualString(t, mock.LastCodeVerifier(), "verifier-a")
	test.IsEqualBool(t, isCookieCleared(rrA, nameA), true)
	test.IsEqualBool(t, findCookie(rrA, nameB) == nil, true)

	// Tab B completes afterwards. The cookie of A is gone, the one of B is still there
	reqB := httptest.NewRequest("GET", "/oauth-callback?state=state-b&code=code-b", nil)
	reqB.AddCookie(&http.Cookie{Name: nameB, Value: "verifier-b"})
	rrB := httptest.NewRecorder()
	HandlerCallback(rrB, reqB)

	test.IsEqualString(t, mock.LastCodeVerifier(), "verifier-b")
	test.IsEqualBool(t, isCookieCleared(rrB, nameB), true)
	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 2)
}

// --- Full flow ---

// The verifier that the login stored in the cookie must match the challenge that was sent to the provider
func TestLoginAndCallback_PKCERoundTrip(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	loginRR := httptest.NewRecorder()
	HandlerLogin(loginRR, httptest.NewRequest("GET", "/login", nil))
	query, flowCookie := parseAuthRedirect(t, loginRR)
	test.IsEqualBool(t, flowCookie != nil, true)

	// The mock provider remembers the challenge, just like a real provider would
	mock.setExpectedChallenge(query.Get("code_challenge"))

	callbackReq := httptest.NewRequest("GET", "/oauth-callback?code=validcode&state="+url.QueryEscape(query.Get("state")), nil)
	callbackReq.AddCookie(flowCookie)
	callbackRR := httptest.NewRecorder()
	HandlerCallback(callbackRR, callbackReq)

	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 1)
	test.IsEqualString(t, mock.LastCodeVerifier(), flowCookie.Value)
	test.IsEqualBool(t, isCookieCleared(callbackRR, flowCookie.Name), true)
}

func TestLoginAndCallback_WrongVerifierIsRejected(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()
	initWithMock(mock)

	loginRR := httptest.NewRecorder()
	HandlerLogin(loginRR, httptest.NewRequest("GET", "/login", nil))
	query, flowCookie := parseAuthRedirect(t, loginRR)
	test.IsEqualBool(t, flowCookie != nil, true)
	mock.setExpectedChallenge(query.Get("code_challenge"))

	// The cookie holds a verifier that does not belong to the challenge
	tampered := &http.Cookie{Name: flowCookie.Name, Value: "some-other-verifier"}
	callbackReq := httptest.NewRequest("GET", "/oauth-callback?code=validcode&state="+url.QueryEscape(query.Get("state")), nil)
	callbackReq.AddCookie(tampered)
	callbackRR := httptest.NewRecorder()
	HandlerCallback(callbackRR, callbackReq)

	test.IsEqualInt(t, callbackRR.Code, http.StatusTemporaryRedirect)
	test.IsEqualBool(t, mock.TokenRequestCount() >= 1, true)
	test.IsEqualInt(t, mock.SuccessfulTokenCount(), 0)
}

// --- Logout ---

func TestParseLogoutEndpoint_NilProvider(t *testing.T) {
	test.IsEqualString(t, parseLogoutEndpoint(nil), "")
}

func TestParseLogoutEndpoint(t *testing.T) {
	mock := newMockOIDCServer()
	defer mock.Close()

	cases := []struct {
		name     string
		endpoint string
		expected string
	}{
		{"valid https", "https://idp.example.com/logout", "https://idp.example.com/logout"},
		{"valid http", "http://localhost:8080/realms/master/protocol/openid-connect/logout",
			"http://localhost:8080/realms/master/protocol/openid-connect/logout"},
		{"not advertised", "", ""},
		{"unsupported scheme", "ftp://idp.example.com/logout", ""},
		{"javascript scheme", "javascript:alert(1)", ""},
		{"no scheme", "//idp.example.com/logout", ""},
		{"no host", "https:///logout", ""},
		{"not a url", "not a url", ""},
		{"unparsable", "http://[::1", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock.setEndSessionEndpoint(tc.endpoint)
			p, err := oidc.NewProvider(context.Background(), mock.URL())
			test.IsNil(t, err)
			test.IsEqualString(t, parseLogoutEndpoint(p), tc.expected)
		})
	}
}

func TestBuildLogoutUrl(t *testing.T) {
	result, err := buildLogoutUrl("https://idp.example.com/realms/test/protocol/openid-connect/logout?foo=bar",
		"my-client", "https://gokapi.example.com/login")
	test.IsNil(t, err)

	u, err := url.Parse(result)
	test.IsNil(t, err)
	test.IsEqualString(t, u.Scheme, "https")
	test.IsEqualString(t, u.Host, "idp.example.com")
	test.IsEqualString(t, u.Path, "/realms/test/protocol/openid-connect/logout")
	test.IsEqualString(t, u.Query().Get("client_id"), "my-client")
	test.IsEqualString(t, u.Query().Get("post_logout_redirect_uri"), "https://gokapi.example.com/login")
	test.IsEqualString(t, u.Query().Get("foo"), "bar") // existing query parameters are preserved
	test.IsEqualString(t, u.Query().Get("id_token_hint"), "")
}

func TestBuildLogoutUrl_EscapesRedirectUri(t *testing.T) {
	result, err := buildLogoutUrl("https://idp.example.com/logout", "my-client", "http://127.0.0.1:53842/login?a=b&c=d")
	test.IsNil(t, err)
	// The redirect URI must be a single, escaped parameter and not leak its own query parameters
	u, err := url.Parse(result)
	test.IsNil(t, err)
	test.IsEqualString(t, u.Query().Get("post_logout_redirect_uri"), "http://127.0.0.1:53842/login?a=b&c=d")
	test.IsEqualString(t, u.Query().Get("c"), "")
}

func TestBuildLogoutUrl_InvalidEndpoint(t *testing.T) {
	result, err := buildLogoutUrl("://missing-scheme", "my-client", "https://gokapi.example.com/login")
	test.IsEqualBool(t, err != nil, true)
	test.IsEqualString(t, result, "")
}

func TestHandlerLogout(t *testing.T) {
	originalEndpoint := logoutEndpoint
	originalClientId := config.ClientID
	originalServerUrl := configuration.Get().ServerUrl
	defer func() {
		logoutEndpoint = originalEndpoint
		config.ClientID = originalClientId
		configuration.Get().ServerUrl = originalServerUrl
	}()
	config.ClientID = "test-client"
	configuration.Get().ServerUrl = "http://127.0.0.1:53842/"

	t.Run("Redirects to provider", func(t *testing.T) {
		logoutEndpoint = "https://idp.example.com/realms/test/protocol/openid-connect/logout"
		rr := httptest.NewRecorder()
		HandlerLogout(rr, httptest.NewRequest("GET", "/oauth-logout", nil))

		test.IsEqualInt(t, rr.Code, http.StatusFound)
		u, err := url.Parse(rr.Header().Get("Location"))
		test.IsNil(t, err)
		test.IsEqualString(t, u.Host, "idp.example.com")
		test.IsEqualString(t, u.Path, "/realms/test/protocol/openid-connect/logout")
		test.IsEqualString(t, u.Query().Get("client_id"), "test-client")
		test.IsEqualString(t, u.Query().Get("post_logout_redirect_uri"), "http://127.0.0.1:53842/login")
	})

	t.Run("Falls back to login without end_session_endpoint", func(t *testing.T) {
		logoutEndpoint = ""
		rr := httptest.NewRecorder()
		HandlerLogout(rr, httptest.NewRequest("GET", "/oauth-logout", nil))

		test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
		test.IsEqualString(t, rr.Header().Get("Location"), "login?consent=true")
	})

	t.Run("Falls back to login with invalid endpoint", func(t *testing.T) {
		logoutEndpoint = "://missing-scheme"
		rr := httptest.NewRecorder()
		HandlerLogout(rr, httptest.NewRequest("GET", "/oauth-logout", nil))

		test.IsEqualInt(t, rr.Code, http.StatusTemporaryRedirect)
		test.IsEqualString(t, rr.Header().Get("Location"), "login?consent=true")
	})
}

// --- Helpers ---

func TestIsLoginRequired(t *testing.T) {
	cases := []struct {
		query           string
		expectedLogin   bool
		expectedConsent bool
	}{
		{"?error=login_required", true, false},
		{"?error=consent_required", false, true},
		{"?error=interaction_required", true, false},
		{"?error=access_denied", false, false},
		{"?error=unknown_error", false, false},
		{"?code=123", false, false},
		{"", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.query, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/"+tc.query, nil)
			test.IsEqualBool(t, isLoginRequired(req), tc.expectedLogin)
			test.IsEqualBool(t, isConsentRequired(req), tc.expectedConsent)
		})
	}
}

func containsString(s, substr string) bool {
	if len(substr) == 0 {
		return true
	}
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
