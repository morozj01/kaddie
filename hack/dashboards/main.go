// Command dashboards writes the Grafana dashboards in deploy/dashboards.
package main

import (
	"fmt"
	"os"

	"github.com/morozj01/kaddie/hack/dashboards/gen"
)

func main() {
	dir := "deploy/dashboards"
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: dashboards are public files.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := gen.Write(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
