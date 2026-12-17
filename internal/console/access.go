package console

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// CloudflareAccess authenticates the assertion from the configured Access application.
// Every identity admitted by that application's sysadmin policy is a console operator.
func CloudflareAccess(ctx context.Context, issuer, audience string) (func(context.Context, string) (Identity, error), error) {
	endpoint, err := url.Parse(issuer)
	if err != nil || endpoint.Scheme != httpsScheme || !strings.HasSuffix(endpoint.Hostname(), ".cloudflareaccess.com") ||
		issuer != "https://"+endpoint.Hostname() || audience == "" {
		return nil, fmt.Errorf("configure a Cloudflare Access team URL and application audience")
	}
	httpCtx := oidc.ClientContext(ctx, &http.Client{Timeout: 8 * time.Second})
	keys := oidc.NewRemoteKeySet(httpCtx, issuer+"/cdn-cgi/access/certs")
	verify := oidc.NewVerifier(issuer, keys, &oidc.Config{ClientID: audience, SupportedSigningAlgs: []string{"RS256"}})
	return verifyAccess(verify), nil
}

func verifyAccess(verify *oidc.IDTokenVerifier) func(context.Context, string) (Identity, error) {
	return func(ctx context.Context, assertion string) (Identity, error) {
		if assertion == "" || len(assertion) > 16384 {
			return Identity{}, fmt.Errorf("missing or invalid Access assertion")
		}
		token, err := verify.Verify(ctx, assertion)
		if err != nil {
			return Identity{}, err
		}
		var claims struct {
			Email string `json:"email"`
			Type  string `json:"type"`
		}
		if err := token.Claims(&claims); err != nil {
			return Identity{}, err
		}
		if token.Subject == "" || claims.Type != "app" || !strings.Contains(claims.Email, "@") {
			return Identity{}, fmt.Errorf("assertion is not a Cloudflare Access user identity")
		}
		return Identity{DisplayName: claims.Email, Role: operatorRole, subject: token.Subject}, nil
	}
}
