package bundle_test

import (
	"context"
	"log"

	"github.com/zoctl/zgap/bundle"
	"github.com/zoctl/zgap/spec"
	"github.com/zoctl/zgap/target"
)

// A program builds a package from a spec made in Go, then installs it on
// this machine. `docs/go.md` shows the same code.
func Example() {
	ctx := context.Background()
	p := &spec.Package{
		Zgap:    spec.Format,
		Name:    "tool",
		Version: "1.0.0",
		Components: []spec.Component{{
			Name: "tool",
			Files: []spec.File{{
				From:   "https://example.com/tool_${ZGAP_OS}_${ZGAP_ARCH}.zip",
				SHA256: spec.Sums{"linux/arm64": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"},
				To:     "/opt/tool/tool.zip",
			}},
		}},
	}
	c, err := bundle.Create(ctx, bundle.CreateOptions{Spec: p, OS: "linux", Arch: "arm64"})
	if err != nil {
		log.Fatal(err)
	}

	// Later, offline:
	o, err := bundle.Open(c.Path, "")
	if err != nil {
		log.Fatal(err)
	}
	defer o.Close()
	if err := bundle.Deploy(ctx, o, target.Local{}, bundle.DeployOptions{}); err != nil {
		log.Fatal(err)
	}
}
