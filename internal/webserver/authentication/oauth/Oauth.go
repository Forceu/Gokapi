package oauth

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/forceu/gokapi/internal/configuration"
	"github.com/forceu/gokapi/internal/helper"
	"github.com/forceu/gokapi/internal/models"
	"github.com/forceu/gokapi/internal/webserver/authentication"
	"github.com/forceu/gokapi/internal/webserver/errorHandling"
	"golang.org/x/oauth2"
)

var config oauth2.Config
var ctx context.Context
var provider *oidc.Provider
var logoutEndpoint string

const cookiePrefixOauth = "gokapi_oauth_"

// Init starts the oauth connection
func Init(baseUrl string, credentials models.AuthenticationConfig) {
	var err error
	ctx = context.Background()
	provider, err = oidc.NewProvider(ctx, credentials.OAuthProvider)
	if err != nil {
		log.Fatal(err)
	}

	logoutEndpoint = parseLogoutEndpoint(provider)
	systemConfig := configuration.Get()
	scopes := []string{oidc.ScopeOpenID, "profile", "email"}
	if systemConfig.Authentication.OAuthGroupScope != "" {
		scopes = append(scopes, systemConfig.Authentication.OAuthGroupScope)
	}
	config = oauth2.Config{
		ClientID:     credentials.OAuthClientId,
		ClientSecret: credentials.OAuthClientSecret,
		Endpoint:     provider.Endpoint(),
		RedirectURL:  baseUrl + "oauth-callback",
		Scopes:       scopes,
	}
}

const (
	promptSilent = iota
	promptSelectAccount
	promptConsent
)

// HandlerLogin is a handler for showing the login screen
func HandlerLogin(w http.ResponseWriter, r *http.Request) {
	// If user clicked logout, force account selection
	if r.URL.Query().Has("consent") {
		initLogin(w, r, promptConsent)
		return
	}
	initLogin(w, r, promptSilent)
}

func initLogin(w http.ResponseWriter, r *http.Request, screenType int) {
	state := helper.GenerateRandomString(32)
	verifier := oauth2.GenerateVerifier()
	setCallbackCookie(w, getFlowCookieName(state), verifier)
	var prompt string
	switch screenType {
	case promptSilent:
		prompt = "none"
	case promptSelectAccount:
		prompt = "select_account"
	case promptConsent:
		prompt = "consent"
	default:
		panic("invalid screen type")
	}
	authURL := config.AuthCodeURL(state,
		oauth2.S256ChallengeOption(verifier),
		oauth2.SetAuthURLParam("prompt", prompt),
	)
	http.Redirect(w, r, authURL, http.StatusFound)
}

func isConsentRequired(r *http.Request) bool {
	return r.URL.Query().Get("error") == "consent_required"
}

func isLoginRequired(r *http.Request) bool {
	errorCode := r.URL.Query().Get("error")
	return errorCode == "login_required" || errorCode == "interaction_required"
}

// HandlerCallback is a handler for processing the oauth callback
func HandlerCallback(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		errorHandling.RedirectToOAuthErrorPage(w, r, "Parameter state was not provided", nil)
		return
	}
	cookieName := getFlowCookieName(state)
	flowCookie, err := r.Cookie(cookieName)
	if err != nil || flowCookie.Value == "" {
		errorHandling.RedirectToOAuthErrorPage(w, r, "No matching login attempt found, please try again", err)
		return
	}
	// Every attempt has its own cookie and it is single-use
	clearCallbackCookie(w, cookieName)
	verifier := flowCookie.Value

	if isConsentRequired(r) {
		initLogin(w, r, promptConsent)
		return
	}
	if isLoginRequired(r) {
		initLogin(w, r, promptSelectAccount)
		return
	}
	oauth2Token, err := config.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(verifier))
	if err != nil {
		errorHandling.RedirectToOAuthErrorPage(w, r, "Failed to exchange token", err)
		return
	}

	userInfo, err := provider.UserInfo(ctx, oauth2.StaticTokenSource(oauth2Token))
	if err != nil {
		errorHandling.RedirectToOAuthErrorPage(w, r, "Failed to get user info", err)
		return
	}
	if userInfo.Email == "" {
		errorHandling.RedirectToOAuthErrorPage(w, r, "An empty email address was provided.\nPlease make sure that you have your"+
			" email address set in your authentication user backend.", nil)
		return
	}
	info := authentication.OAuthUserInfo{
		Subject:    userInfo.Subject,
		Email:      userInfo.Email,
		ClaimsSent: userInfo,
	}
	err = authentication.CheckOauthUserAndRedirect(w, r, info)
	if err != nil {
		errorHandling.RedirectToOAuthErrorPage(w, r, "Failed to continue with login: ", err)
	}
}

func setCallbackCookie(w http.ResponseWriter, name, value string) {
	c := &http.Cookie{
		Name:     name,
		Value:    value,
		MaxAge:   int(time.Hour.Seconds()),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	}
	http.SetCookie(w, c)
}

func clearCallbackCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		MaxAge:   -1,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// parseLogoutEndpoint parses the endpoint for ending the session from the provider claims.
func parseLogoutEndpoint(oidcProvider *oidc.Provider) string {
	if oidcProvider == nil {
		return ""
	}
	var claims struct {
		EndSessionEndpoint string `json:"end_session_endpoint"`
	}
	err := oidcProvider.Claims(&claims)
	if err != nil {
		return ""
	}
	u, err := url.Parse(claims.EndSessionEndpoint)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	return claims.EndSessionEndpoint
}

// buildLogoutUrl creates the RP-initiated logout URL. Without an id_token_hint, the
// provider identifies the client by client_id
func buildLogoutUrl(endpoint, clientId, postLogoutRedirect string) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("client_id", clientId)
	q.Set("post_logout_redirect_uri", postLogoutRedirect)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// HandlerLogout ends the session at the identity provider. The Gokapi session has
// already been removed by authentication.Logout. If the provider has no
// end_session_endpoint, the user is sent to the login page instead
func HandlerLogout(w http.ResponseWriter, r *http.Request) {
	if logoutEndpoint == "" {
		helper.RedirectRelative(w, "login?consent=true")
		return
	}
	logoutUrl, err := buildLogoutUrl(logoutEndpoint, config.ClientID, configuration.Get().ServerUrl+"login")
	if err != nil {
		helper.RedirectRelative(w, "login?consent=true")
		return
	}
	http.Redirect(w, r, logoutUrl, http.StatusFound)
}

// getFlowCookieName returns the name of the cookie that belongs to one login attempt.
// The state is hashed so the name is always a valid cookie name
func getFlowCookieName(state string) string {
	return cookiePrefixOauth + strings.TrimRight(helper.Sha256Sum(state), "=")
}
