package console

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestAccessAssertion(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://example.cloudflareaccess.com"
	verify := oidc.NewVerifier(issuer, &oidc.StaticKeySet{PublicKeys: []crypto.PublicKey{&key.PublicKey}}, &oidc.Config{
		ClientID: "kfm-audience", SupportedSigningAlgs: []string{"RS256"},
	})
	auth := verifyAccess(verify)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, audience, assertionType, email string
		expiry                               time.Duration
		allowed                              bool
	}{
		{"sysadmin", "kfm-audience", "app", "operator@example.com", time.Hour, true},
		{"different application", "other", "app", "operator@example.com", time.Hour, false},
		{"global token", "kfm-audience", "org", "operator@example.com", time.Hour, false},
		{"service identity", "kfm-audience", "app", "", time.Hour, false},
		{"expired", "kfm-audience", "app", "operator@example.com", -time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertion, err := jwt.Signed(signer).Claims(jwt.Claims{
				Issuer: issuer, Subject: "user-id", Audience: jwt.Audience{tc.audience},
				Expiry: jwt.NewNumericDate(time.Now().Add(tc.expiry)),
			}).Claims(map[string]any{"type": tc.assertionType, "email": tc.email}).Serialize()
			if err != nil {
				t.Fatal(err)
			}
			identity, err := auth(context.Background(), assertion)
			if tc.allowed != (err == nil) || (tc.allowed && identity.Role != "Operator") {
				t.Fatalf("allowed = %v, identity = %+v, err = %v", tc.allowed, identity, err)
			}
		})
	}
}
