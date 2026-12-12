// Command oidc-issuer serves the mock OIDC issuer over TLS. test/infra runs
// it as a container on the kind network so the kube-apiserver can fetch its
// discovery document and keys, and a browser can sign in through /authorize.
package main

import (
	"flag"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/kaddieorg/kaddie/test/mocks/oidc"
)

type users []oidc.User

func (u *users) String() string { return "" }

func (u *users) Set(v string) error {
	sub, groups, _ := strings.Cut(v, "=")
	user := oidc.User{Subject: sub}
	if strings.Contains(sub, "@") {
		user.Email = sub
	}
	if groups != "" {
		user.Groups = strings.Split(groups, ",")
	}
	*u = append(*u, user)
	return nil
}

func main() {
	issuerURL := flag.String("issuer", "https://kaddie-oidc:8443", "issuer URL placed in tokens and discovery")
	listen := flag.String("listen", ":8443", "listen address")
	cert := flag.String("tls-cert", "/certs/tls.crt", "TLS certificate")
	key := flag.String("tls-key", "/certs/tls.key", "TLS key")
	defaultUser := flag.String("default-user", "", "login_hint /authorize uses when the request has none")
	noEndSession := flag.Bool("no-end-session", false, "leave end_session_endpoint out of discovery")
	secretFile := flag.String("client-secret-file", "", "file holding the client secret the token endpoint requires; empty requires none")
	ttl := flag.Duration("id-token-ttl", time.Hour, "lifetime of ID tokens from the authorization code flow")
	var us users
	flag.Var(&us, "user", "a user /authorize can sign in, sub[=group,group] (repeatable)")
	flag.Parse()

	iss, err := oidc.New(*issuerURL)
	if err != nil {
		log.Fatal(err)
	}
	for _, u := range us {
		iss.AddUser(u)
	}
	iss.SetDefaultUser(*defaultUser)
	secret := ""
	if *secretFile != "" {
		b, err := os.ReadFile(*secretFile)
		if err != nil {
			log.Fatal(err)
		}
		secret = strings.TrimSpace(string(b))
	}
	iss.SetOptions(*noEndSession, secret, *ttl)
	srv := &http.Server{Addr: *listen, Handler: iss.Handler(), ReadHeaderTimeout: 5 * time.Second}
	log.Printf("mock OIDC issuer %s listening on %s", *issuerURL, *listen)
	log.Fatal(srv.ListenAndServeTLS(*cert, *key))
}
