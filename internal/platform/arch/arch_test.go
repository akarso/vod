package arch_test

import (
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const mod = "github.com/akarso/vod"

func load(t *testing.T) []*packages.Package {
	t.Helper()
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../../.."}, mod+"/internal/...")
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// module returns "catalog" and layer "domain" for github.com/akarso/vod/internal/catalog/domain/x.
func parts(path string) (module, layer string, ok bool) {
	rest, found := strings.CutPrefix(path, mod+"/internal/")
	if !found {
		return "", "", false
	}
	p := strings.Split(rest, "/")
	if len(p) < 2 {
		return "", "", false
	}
	return p[0], p[1], true
}

func TestDomainImportsOnlyStdlib(t *testing.T) {
	for _, p := range load(t) {
		if _, layer, ok := parts(p.PkgPath); !ok || layer != "domain" {
			continue
		}
		for imp := range p.Imports {
			if strings.Contains(strings.SplitN(imp, "/", 2)[0], ".") {
				t.Errorf("%s imports non-stdlib %s", p.PkgPath, imp)
			}
		}
	}
}

func TestNoCrossModuleAdapterImports(t *testing.T) {
	for _, p := range load(t) {
		m, _, ok := parts(p.PkgPath)
		if !ok {
			continue
		}
		for imp := range p.Imports {
			im, il, ok := parts(imp)
			if ok && il == "adapters" && im != m {
				t.Errorf("%s imports adapters of other module: %s", p.PkgPath, imp)
			}
		}
	}
}
