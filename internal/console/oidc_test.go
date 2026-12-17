package console

import (
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"
)

func TestConsoleOIDC(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.EdDSA, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const issuer, client = "https://identity.example.test", "console"
	for _, tc := range []struct {
		name, audience, nonceOverride string
		groups                        []string
		wantStatus                    int
		wantRole                      string
	}{
		{"operator", client, "", []string{"ops"}, http.StatusSeeOther, operatorRole},
		{"viewer", client, "", []string{"readers"}, http.StatusSeeOther, viewerRole},
		{"unassigned", client, "", []string{"unrelated"}, http.StatusForbidden, ""},
		{"wrong audience", "another-app", "", []string{"ops"}, http.StatusUnauthorized, ""},
		{"wrong nonce", client, "wrong", []string{"ops"}, http.StatusUnauthorized, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var authQuery url.Values
			tokenEndpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseForm(); err != nil {
					t.Error(err)
				}
				verifier := r.Form.Get("code_verifier")
				if verifier == "" || oauth2.S256ChallengeFromVerifier(verifier) != authQuery.Get("code_challenge") {
					t.Error("token exchange did not send the original PKCE verifier")
				}
				nonce := authQuery.Get("nonce")
				if tc.nonceOverride != "" {
					nonce = tc.nonceOverride
				}
				token, err := jwt.Signed(signer).Claims(jwt.Claims{
					Issuer: issuer, Subject: "stable-subject", Audience: jwt.Audience{tc.audience},
					Expiry: jwt.NewNumericDate(time.Now().Add(10 * time.Minute)),
				}).Claims(map[string]any{
					"nonce": nonce, "groups": tc.groups, "preferred_username": "user@example.test",
				}).Serialize()
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]string{
					"access_token": "unused", "token_type": "Bearer", "id_token": token,
				}); err != nil {
					t.Error(err)
				}
			}))
			defer tokenEndpoint.Close()
			login := &OIDCLogin{
				oauth: oauth2.Config{
					ClientID: client, ClientSecret: "fixture",
					Endpoint:    oauth2.Endpoint{AuthURL: issuer + "/authorize", TokenURL: tokenEndpoint.URL},
					RedirectURL: "https://kfm.example.test" + oidcCallbackPath,
				},
				verifier: oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{pub}}, &oidc.Config{
					ClientID: client, SupportedSigningAlgs: []string{string(jose.EdDSA)},
				}),
				httpClient: tokenEndpoint.Client(), operatorGroups: []string{"ops"}, viewerGroups: []string{"readers"},
				flows: make(map[string]oidcFlow), sessions: make(map[string]oidcSession),
			}

			start := httptest.NewRecorder()
			login.login(start, httptest.NewRequest(http.MethodGet, "/api/v1/session/login", nil), "/profiles")
			target, err := url.Parse(start.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			authQuery = target.Query()
			flowCookies := start.Result().Cookies()
			if start.Code != http.StatusSeeOther || authQuery.Get("nonce") == "" || authQuery.Get("code_challenge_method") != "S256" ||
				len(flowCookies) != 1 || !flowCookies[0].HttpOnly || !flowCookies[0].Secure {
				t.Fatal("sign-in did not issue a browser-bound OIDC authorization")
			}
			callbackURL := oidcCallbackPath + "?code=code&state=" + url.QueryEscape(authQuery.Get("state"))
			cb := httptest.NewRequest(http.MethodGet, callbackURL, nil)
			withoutCookie := httptest.NewRecorder()
			login.callback(withoutCookie, cb)
			if withoutCookie.Code != http.StatusBadRequest {
				t.Fatalf("callback without original cookie returned %d", withoutCookie.Code)
			}
			cb.AddCookie(flowCookies[0])
			result := httptest.NewRecorder()
			login.callback(result, cb)
			if result.Code != tc.wantStatus {
				t.Fatalf("callback returned %d, want %d (%s)", result.Code, tc.wantStatus, result.Body.String())
			}
			replay := httptest.NewRecorder()
			login.callback(replay, cb)
			if replay.Code != http.StatusBadRequest {
				t.Fatalf("callback replay returned %d", replay.Code)
			}
			if tc.wantRole == "" {
				return
			}
			if result.Header().Get("Location") != "/profiles" {
				t.Fatal("callback lost the verified return path")
			}
			request := httptest.NewRequest(http.MethodGet, "/api/v1/session", nil)
			for _, cookie := range result.Result().Cookies() {
				if cookie.Name == oidcSessionCookie {
					request.AddCookie(cookie)
				}
			}
			identity, err := login.authenticate(request)
			if err != nil || identity.Role != tc.wantRole || identity.subject != "stable-subject" {
				t.Fatalf("session identity = %+v, err = %v", identity, err)
			}
			assertOIDCWriteRole(t, login, request, tc.wantRole)
			signedOut := httptest.NewRecorder()
			login.logout(signedOut, request)
			if _, err := login.authenticate(request); signedOut.Code != http.StatusNoContent || err == nil {
				t.Fatal("logout failed to revoke the browser session")
			}
		})
	}
}

func assertOIDCWriteRole(t *testing.T, login *OIDCLogin, request *http.Request, role string) {
	t.Helper()
	server := &Server{oidc: login, origin: "https://kfm.example.test"}
	mutate := server.secure(func(w http.ResponseWriter, _ *http.Request, _ Identity) {
		w.WriteHeader(http.StatusNoContent)
	})
	post := httptest.NewRequest(http.MethodPost, "/api/v1/services/test/demo/operations", strings.NewReader("{}"))
	post.Header.Set("Cookie", request.Header.Get("Cookie"))
	crossOrigin := httptest.NewRecorder()
	mutate(crossOrigin, post)
	if crossOrigin.Code != http.StatusForbidden {
		t.Fatal("mutation accepted without the console origin")
	}
	post.Header.Set("Origin", server.origin)
	sameOrigin := httptest.NewRecorder()
	mutate(sameOrigin, post)
	if (sameOrigin.Code == http.StatusNoContent) != (role == operatorRole) {
		t.Fatal("mutation authorization did not enforce the operator role")
	}
}
