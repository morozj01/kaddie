// Command kaddie-tools is a Kaddie component. It is a placeholder until its phase of
// the implementation plan lands; for now it loads the redaction key and reports its
// version.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/morozj01/kaddie/pkg/redact"
	"github.com/morozj01/kaddie/pkg/version"
)

// defaultKeyFile is where the kaddie-tools Deployment mounts the
// kaddie-redaction-key Secret's hmacKey (implementation plan T5.3).
const defaultKeyFile = "/var/run/secrets/kaddie/redaction/hmacKey"

// keyHelp tells the installer which Secret holds the key and how to create
// it (implementation plan decision 14).
const keyHelp = `kaddie-tools: the key is the hmacKey entry of the Secret kaddie-redaction-key in kaddie-system. Create it with:
  kubectl -n kaddie-system create secret generic kaddie-redaction-key --from-literal=hmacKey="$(openssl rand -base64 32)"`

func main() {
	keyFile := flag.String("redaction-key-file", defaultKeyFile, "file holding the HMAC key for redaction tags")
	flag.Parse()
	if _, err := redact.LoadKey(*keyFile); err != nil {
		fmt.Fprintln(os.Stderr, "kaddie-tools:", err)
		fmt.Fprintln(os.Stderr, keyHelp)
		os.Exit(1)
	}
	fmt.Println(version.String("kaddie-tools"))
}
