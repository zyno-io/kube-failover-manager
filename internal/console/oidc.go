package console

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	oidcCallbackPath  = apiRoot + "/session/callback"
	oidcFlowCookie    = "__Host-kfm-flow"
	oidcSessionCookie = "__Host-kfm-session"
	oidcFlowTTL       = 5 * time.Minute
	oidcSessionTTL    = time.Hour
	oidcEntryLimit    = 512
	viewerRole        = "Viewer"
)

type OIDCConfig struct {
	Origin         string
	Issuer         string
	ClientID       string
	ClientSecret   string
	OperatorGroups []string
	ViewerGroups   []string
}

type oidcFlow struct {
	nonce, verifier, returnTo string
	expires                   time.Time
}

type oidcSession struct {
	identity Identity
	expires  time.Time
}

// OIDCLogin keeps bounded authorization transactions and sessions in the console
// process. Browsers receive only opaque cookies, and a restart clears sessions.
type OIDCLogin struct {
	oauth          oauth2.Config
	verifier       *oidc.IDTokenVerifier
	httpClient     *http.Client
	operatorGroups []string
	viewerGroups   []string
	mu             sync.Mutex
	flows          map[string]oidcFlow
	sessions       map[string]oidcSession
}

func NewOIDCLogin(ctx context.Context, cfg OIDCConfig) (*OIDCLogin, error) {
	origin, originErr := url.Parse(cfg.Origin)
	issuer, issuerErr := url.Parse(cfg.Issuer)
	if originErr != nil || origin.Scheme != httpsScheme || origin.Hostname() == "" ||
		origin.User != nil || cfg.Origin != "https://"+origin.Host ||
		issuerErr != nil || issuer.Scheme != httpsScheme || issuer.Hostname() == "" ||
		issuer.User != nil || issuer.RawQuery != "" || issuer.Fragment != "" ||
		cfg.ClientID == "" || cfg.ClientSecret == "" || len(cfg.OperatorGroups)+len(cfg.ViewerGroups) == 0 {
		return nil, fmt.Errorf("OIDC requires an HTTPS issuer and origin, confidential client and explicit access groups")
	}
	for _, groups := range [][]string{cfg.OperatorGroups, cfg.ViewerGroups} {
		if slices.ContainsFunc(groups, func(group string) bool { return strings.TrimSpace(group) == "" }) {
			return nil, fmt.Errorf("OIDC access groups must be nonempty")
		}
	}
	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	discoveryContext := oidc.ClientContext(ctx, client)
	provider, err := oidc.NewProvider(discoveryContext, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("discover console OIDC issuer: %w", err)
	}
	endpoint := provider.Endpoint()
	var discovery struct {
		JWKSURL string `json:"jwks_uri"`
	}
	if err := provider.Claims(&discovery); err != nil {
		return nil, fmt.Errorf("read console OIDC discovery endpoints: %w", err)
	}
	for _, address := range []string{endpoint.AuthURL, endpoint.TokenURL, discovery.JWKSURL} {
		u, err := url.Parse(address)
		if err != nil || u.Scheme != httpsScheme || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return nil, fmt.Errorf("OIDC discovery endpoints must use HTTPS")
		}
	}
	return &OIDCLogin{
		oauth: oauth2.Config{
			ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, Endpoint: endpoint,
			RedirectURL: cfg.Origin + oidcCallbackPath, Scopes: []string{oidc.ScopeOpenID, "profile"},
		},
		verifier:   provider.VerifierContext(discoveryContext, &oidc.Config{ClientID: cfg.ClientID}),
		httpClient: client, operatorGroups: slices.Clone(cfg.OperatorGroups), viewerGroups: slices.Clone(cfg.ViewerGroups),
		flows: make(map[string]oidcFlow), sessions: make(map[string]oidcSession),
	}, nil
}

func oidcCookie(w http.ResponseWriter, name, value string, lifetime time.Duration) {
	maxAge := int(lifetime / time.Second)
	if maxAge <= 0 {
		maxAge = -1
	}
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge, Secure: true,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	})
}

func (o *OIDCLogin) login(w http.ResponseWriter, r *http.Request, path string) {
	now := time.Now()
	state := rand.Text()
	flow := oidcFlow{
		nonce: rand.Text(), verifier: oauth2.GenerateVerifier(), returnTo: path,
		expires: now.Add(oidcFlowTTL),
	}
	o.mu.Lock()
	maps.DeleteFunc(o.flows, func(_ string, item oidcFlow) bool { return !item.expires.After(now) })
	if len(o.flows) >= oidcEntryLimit {
		o.mu.Unlock()
		problem(w, http.StatusServiceUnavailable, "sign-in-busy", "Try signing in again shortly")
		return
	}
	o.flows[state] = flow
	o.mu.Unlock()
	oidcCookie(w, oidcFlowCookie, state, oidcFlowTTL)
	http.Redirect(w, r, o.oauth.AuthCodeURL(state, oidc.Nonce(flow.nonce), oauth2.S256ChallengeOption(flow.verifier)), http.StatusSeeOther)
}

func (o *OIDCLogin) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	cookie, err := r.Cookie(oidcFlowCookie)
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	if err != nil || state == "" || state != cookie.Value {
		problem(w, http.StatusBadRequest, "invalid-sign-in", "Start a new sign-in")
		return
	}
	o.mu.Lock()
	flow, found := o.flows[state]
	delete(o.flows, state)
	o.mu.Unlock()
	oidcCookie(w, oidcFlowCookie, "", 0)
	if !found || !flow.expires.After(time.Now()) || code == "" {
		problem(w, http.StatusBadRequest, "invalid-sign-in", "Start a new sign-in")
		return
	}

	ctx := oidc.ClientContext(r.Context(), o.httpClient)
	token, err := o.oauth.Exchange(ctx, code, oauth2.VerifierOption(flow.verifier))
	if err != nil {
		problem(w, http.StatusUnauthorized, "sign-in-failed", "OIDC sign-in failed")
		return
	}
	rawIDToken, _ := token.Extra("id_token").(string)
	idToken, err := o.verifier.Verify(ctx, rawIDToken)
	if err != nil || idToken.Nonce != flow.nonce || idToken.Subject == "" {
		problem(w, http.StatusUnauthorized, "sign-in-failed", "OIDC sign-in failed")
		return
	}
	identity, err := o.identity(idToken)
	if err != nil {
		problem(w, http.StatusForbidden, "forbidden", "Your account has no console role")
		return
	}

	now := time.Now()
	expires := idToken.Expiry
	if end := now.Add(oidcSessionTTL); end.Before(expires) {
		expires = end
	}
	if !expires.After(now) {
		problem(w, http.StatusUnauthorized, "sign-in-failed", "OIDC sign-in failed")
		return
	}
	sessionID := rand.Text()
	o.mu.Lock()
	maps.DeleteFunc(o.sessions, func(_ string, item oidcSession) bool { return !item.expires.After(now) })
	if previous, err := r.Cookie(oidcSessionCookie); err == nil {
		delete(o.sessions, previous.Value)
	}
	if len(o.sessions) >= oidcEntryLimit {
		o.mu.Unlock()
		problem(w, http.StatusServiceUnavailable, "sign-in-busy", "Try signing in again shortly")
		return
	}
	o.sessions[sessionID] = oidcSession{identity: identity, expires: expires}
	o.mu.Unlock()
	oidcCookie(w, oidcSessionCookie, sessionID, expires.Sub(now))
	http.Redirect(w, r, flow.returnTo, http.StatusSeeOther)
}

func (o *OIDCLogin) identity(token *oidc.IDToken) (Identity, error) {
	var claims struct {
		Username string   `json:"preferred_username"`
		Groups   []string `json:"groups"`
	}
	if err := token.Claims(&claims); err != nil {
		return Identity{}, err
	}
	identity := Identity{DisplayName: claims.Username, subject: token.Subject}
	if identity.DisplayName == "" {
		identity.DisplayName = token.Subject
	}
	switch {
	case slices.ContainsFunc(claims.Groups, func(group string) bool { return slices.Contains(o.operatorGroups, group) }):
		identity.Role = operatorRole
	case slices.ContainsFunc(claims.Groups, func(group string) bool { return slices.Contains(o.viewerGroups, group) }):
		identity.Role = viewerRole
	default:
		return Identity{}, fmt.Errorf("OIDC identity lacks a console group")
	}
	return identity, nil
}

func (o *OIDCLogin) authenticate(r *http.Request) (Identity, error) {
	cookie, err := r.Cookie(oidcSessionCookie)
	if err != nil {
		return Identity{}, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	session, found := o.sessions[cookie.Value]
	if !found || !session.expires.After(time.Now()) {
		delete(o.sessions, cookie.Value)
		return Identity{}, fmt.Errorf("OIDC session expired")
	}
	return session.identity, nil
}

func (o *OIDCLogin) logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(oidcSessionCookie); err == nil {
		o.mu.Lock()
		delete(o.sessions, cookie.Value)
		o.mu.Unlock()
	}
	oidcCookie(w, oidcSessionCookie, "", 0)
	w.WriteHeader(http.StatusNoContent)
}
