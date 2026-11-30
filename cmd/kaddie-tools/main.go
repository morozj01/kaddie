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

// defaultKeyFile is where the chart mounts the kaddie-redaction-key Secret's
// hmacKey.
const defaultKeyFile = "/var/run/secrets/kaddie/redaction/hmacKey"

func main() {
	keyFile := flag.String("redaction-key-file", defaultKeyFile, "file holding the HMAC key for redaction tags")
	flag.Parse()
	if _, err := redact.LoadKey(*keyFile); err != nil {
		fmt.Fprintln(os.Stderr, "kaddie-tools:", err)
		os.Exit(1)
	}
	fmt.Println(version.String("kaddie-tools"))
}
