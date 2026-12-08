// Package archtest enforces the dependency rule: core packages hold business rules and
// reach databases, processes, HTTP and terminals only through interfaces they declare.
// Concrete infrastructure lives in adapter packages, wired together in internal/app.
package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"testing"
)

const module = "personal-ai-workspace/"

// adapters may import infrastructure. Every other package under internal/ is core, so a
// new package is checked unless it is added here on purpose. Core packages must not
// import adapters either: that would bring the adapter's infrastructure with it.
var adapters = map[string]string{
	"internal/api":                  "inbound HTTP/WebSocket adapter",
	"internal/app":                  "composition root",
	"internal/storage/sqlite":       "SQLite repositories",
	"internal/session":              "tmux adapter",
	"internal/selftest":             "end-to-end self-test driver",
	"internal/snapshot":             "screenshot tool",
	"internal/agent/claude":         "Claude CLI adapter",
	"internal/agent/codex":          "Codex CLI adapter",
	"internal/agent/mock":           "mock agent adapter",
	"internal/agent/hookclient":     "HTTP client of the `hostd hook` command",
	"internal/power":                "OS keep-awake adapter (caffeinate)",
	"internal/notification/webpush": "Web Push sender (HTTP to push services)",
	"internal/notification/webhook": "Teams webhook sender (HTTP)",
}

// forbidden third-party and standard library imports (exact or as a path prefix) for
// core packages, in addition to the adapter packages above.
var forbidden = []string{
	"gorm.io/",
	"github.com/glebarez/sqlite",
	"database/sql",
	"github.com/gin-gonic/",
	"github.com/gorilla/websocket",
	"os/exec",
	"net/http",
	"github.com/shirou/gopsutil/",
}

// allowlist holds today's violations. It only shrinks: remove an entry in the same
// change that removes the import. TestAllowlistHasNoStaleEntries fails when an entry
// is no longer needed.
var allowlist = map[string][]string{
	"internal/agent":    {"os/exec"},
	"internal/approval": {"gorm.io/gorm"},
	"internal/command":  {"gorm.io/gorm"},
	"internal/resource": {"github.com/shirou/gopsutil/v4/cpu", "github.com/shirou/gopsutil/v4/disk",
		"github.com/shirou/gopsutil/v4/load", "github.com/shirou/gopsutil/v4/mem", "gorm.io/gorm"},
	"internal/security": {"gorm.io/gorm"},
	"internal/task": {"gorm.io/gorm", "gorm.io/gorm/clause", module + "internal/agent/hookclient",
		module + "internal/session"},
	"internal/usage":     {"gorm.io/gorm", "gorm.io/gorm/clause"},
	"internal/workspace": {"gorm.io/gorm", "os/exec"},
}

// TestCoreImportsNoInfrastructure fails when a core package imports a forbidden package
// that the allowlist does not name.
func TestCoreImportsNoInfrastructure(t *testing.T) {
	for _, v := range violations(t) {
		if !contains(allowlist[v.pkg], v.imp) {
			t.Errorf("%s imports %s: core packages must not import infrastructure or adapters. "+
				"Declare an interface in %s and implement it in an adapter package wired in internal/app.",
				v.pkg, v.imp, v.pkg)
		}
	}
}

// TestAllowlistHasNoStaleEntries fails when an allowlisted import is gone, so the list
// shrinks with every fix.
func TestAllowlistHasNoStaleEntries(t *testing.T) {
	found := map[string]bool{}
	for _, v := range violations(t) {
		found[v.pkg+" "+v.imp] = true
	}
	for pkg, imps := range allowlist {
		if _, ok := adapters[pkg]; ok {
			t.Errorf("%s is an adapter and needs no allowlist entry", pkg)
		}
		for _, imp := range imps {
			if !found[pkg+" "+imp] {
				t.Errorf("allowlist entry %s -> %s is no longer used: remove it", pkg, imp)
			}
		}
	}
}

type violation struct{ pkg, imp string }

var (
	listOnce sync.Once
	listed   []violation
	listErr  error
)

// violations lists the forbidden direct imports of every core package, test files
// excluded. go list runs once per test binary.
func violations(t *testing.T) []violation {
	t.Helper()
	listOnce.Do(func() { listed, listErr = scan() })
	if listErr != nil {
		t.Fatal(listErr)
	}
	return listed
}

// minPackages guards against go list silently scanning nothing (wrong directory, module
// rename): the check would then pass with an empty allowlist.
const minPackages = 15

func scan() ([]violation, error) {
	out, err := exec.Command("go", "list", "-json", module+"internal/...").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, errors.New("go list: " + err.Error() + "\n" + string(ee.Stderr))
		}
		return nil, errors.New("go list: " + err.Error())
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var vs []violation
	packages := 0
	for {
		var p struct {
			ImportPath string
			Imports    []string
		}
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, errors.New("decode go list output: " + err.Error())
		}
		packages++
		pkg := strings.TrimPrefix(p.ImportPath, module)
		if _, ok := adapters[pkg]; ok {
			continue
		}
		for _, imp := range p.Imports {
			if isForbidden(imp) {
				vs = append(vs, violation{pkg, imp})
			}
		}
	}
	if packages < minPackages {
		return nil, errors.New("go list returned too few packages: is it scanning the module?")
	}
	sort.Slice(vs, func(i, j int) bool { return vs[i].pkg+vs[i].imp < vs[j].pkg+vs[j].imp })
	return vs, nil
}

func isForbidden(imp string) bool {
	if _, ok := adapters[strings.TrimPrefix(imp, module)]; ok && strings.HasPrefix(imp, module) {
		return true
	}
	for _, f := range forbidden {
		if imp == f || strings.HasPrefix(imp, strings.TrimSuffix(f, "/")+"/") {
			return true
		}
	}
	return false
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// TestDomainImportsOnlyStdlib keeps the domain package at the centre: it may use the
// standard library, nothing from this module or third parties.
func TestDomainImportsOnlyStdlib(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, module+"internal/domain").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for _, imp := range strings.Fields(string(out)) {
		if first, _, _ := strings.Cut(imp, "/"); strings.Contains(first, ".") || strings.HasPrefix(imp, module) {
			t.Errorf("internal/domain imports %s: the domain may only import the standard library", imp)
		}
	}
}
