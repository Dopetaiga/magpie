package proc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/blang/semver"
)

// Version is what the CLI at bin says its version is: the version in the
// package.json of the npm package it is a file of, read rather than run,
// else what bin --version prints (stdout and stderr, ANSI and all), "" when
// it says nothing. A run that fails other than by taking too long isn't
// made again until the binary changes (#864): macOS stops a program XProtect flags with
// a "contains malware" alert on each start, and a CLI asked its version
// every few minutes put one up every time magpie's window opened. An npm
// CLI isn't run at all: its package says the version its --version would.
func Version(bin string) string {
	real, err := RealPath(bin)
	if err != nil {
		real = bin
	}
	st, err := os.Stat(real)
	if err != nil {
		return ""
	}
	if v := npmVersion(real); v != "" {
		return v
	}
	if v := shimVersion(real); v != "" {
		return v
	}
	stamp := fmt.Sprint(real, st.Size(), st.ModTime().UnixNano())
	versionsFailed.Lock()
	failed := versionsFailed.m[bin] == stamp
	versionsFailed.Unlock()
	if failed {
		return ""
	}
	out, err := runVersion(bin)
	// a run cut off by the timeout (a busy machine, a slow first start) is
	// made again; one that ran and said nothing, or couldn't start, is not.
	// One that answered is asked again as its caller likes: what it says
	// may come from a file beside it that an update changes.
	if out == "" && !errors.Is(err, context.DeadlineExceeded) {
		versionsFailed.Lock()
		versionsFailed.m[bin] = stamp
		versionsFailed.Unlock()
	}
	return out
}

// versionsFailed is, for each CLI whose run failed, the binary it was.
var versionsFailed = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

// runVersion runs bin --version with nothing on its stdin; a var so tests
// can count the runs.
var runVersion = func(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := ProbeContext(ctx, bin, "--version")
	cmd.Stdin = nil // /dev/null: one that would ask something gets nothing
	// Cline checks for an update on every start, --version too, and at exit
	// spawns a detached npm install -g cline@latest the user never asked
	// for (新v学员 on Discord); asking its version mustn't update it.
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "CLINE_NO_AUTO_UPDATE=1")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	// one that says its version and exits non-zero has still said it
	return strings.TrimSpace(string(out)), err
}

// npmVersion is the version of the npm package the file at real is in
// (…/node_modules/@openai/codex/bin/codex.js is in @openai/codex), "" when
// it is in none.
func npmVersion(real string) string {
	for d := filepath.Dir(real); ; d = filepath.Dir(d) {
		up := filepath.Dir(d)
		if up == d {
			return ""
		}
		if filepath.Base(up) == "node_modules" || strings.HasPrefix(filepath.Base(up), "@") && filepath.Base(filepath.Dir(up)) == "node_modules" {
			b, err := os.ReadFile(filepath.Join(d, "package.json"))
			if err != nil {
				return ""
			}
			if filepath.Base(real) == "codex.exe" && len(b) <= codexManifestLimit {
				var child struct{ Name, Version string }
				if json.Unmarshal(b, &child) == nil {
					if child.Name == codexPackage {
						return codexWrapperVersion(real, d, child.Version)
					}
					return child.Version
				}
			}
			var p struct{ Version string }
			if json.Unmarshal(b, &p) != nil {
				return ""
			}
			return p.Version
		}
	}
}

const codexPackage = "@openai/codex"
const codexManifestLimit = 64 << 10

// Codex's Windows binary is in an npm alias whose own version includes
// the platform (#9792). Keep the nearest version unless the wrapper owns it.
func codexWrapperVersion(real, dir, nearest string) string {
	alias := filepath.Base(dir)
	var target string
	switch alias {
	case "codex-win32-x64":
		target = "x86_64-pc-windows-msvc"
	case "codex-win32-arm64":
		target = "aarch64-pc-windows-msvc"
	default:
		return nearest
	}
	root, ok := strings.CutSuffix(filepath.ToSlash(dir), "/node_modules/@openai/"+alias)
	if !ok || !strings.HasSuffix(root, "/node_modules/"+codexPackage) || real != filepath.Join(dir, "vendor", target, "bin", "codex.exe") {
		return nearest
	}
	if _, err := semver.Parse(nearest); err != nil {
		return nearest
	}
	f, err := os.Open(filepath.Join(root, "package.json"))
	if err != nil {
		return nearest
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, codexManifestLimit+1))
	var wrapper struct {
		Name, Version        string
		OptionalDependencies map[string]string
	}
	if err != nil || len(b) > codexManifestLimit || json.Unmarshal(b, &wrapper) != nil || wrapper.Name != codexPackage ||
		wrapper.OptionalDependencies["@openai/"+alias] != "npm:"+codexPackage+"@"+nearest {
		return nearest
	}
	if _, err := semver.Parse(wrapper.Version); err != nil {
		return nearest
	}
	return wrapper.Version
}

// shimVersion is the version of the npm package a shim at real starts, ""
// when real is no shim. npm on Windows puts a cline.cmd (and .ps1, and a sh
// script) beside node_modules, not a link into it, so npmVersion can't
// follow it; the shim names %dp0%\node_modules\cline\bin\cline, and that
// package's package.json says the version without running anything.
func shimVersion(real string) string {
	st, err := os.Stat(real)
	if err != nil || st.IsDir() || st.Size() > 64<<10 {
		return ""
	}
	b, err := os.ReadFile(real)
	if err != nil {
		return ""
	}
	text := strings.ReplaceAll(string(b), `\`, "/")
	const nm = "/node_modules/"
	i := strings.Index(text, nm)
	if i < 0 {
		return ""
	}
	parts := strings.SplitN(text[i+len(nm):], "/", 3)
	if len(parts) < 2 {
		return ""
	}
	pkg := parts[0]
	if strings.HasPrefix(pkg, "@") {
		pkg += "/" + parts[1]
	}
	if pkg == "" || strings.ContainsAny(pkg, " \t\r\n\"'%$") {
		return ""
	}
	var p struct {
		Version string `json:"version"`
	}
	b, err = os.ReadFile(filepath.Join(filepath.Dir(real), "node_modules", filepath.FromSlash(pkg), "package.json"))
	if err != nil || json.Unmarshal(b, &p) != nil {
		return ""
	}
	return p.Version
}

// PackageVersion is the version of the npm package the CLI at bin is a
// file of, or that the npm shim at bin starts, read from its package.json
// without running anything; "" when bin is in no package.
func PackageVersion(bin string) string {
	real, err := RealPath(bin)
	if err != nil {
		real = bin
	}
	if v := npmVersion(real); v != "" {
		return v
	}
	return shimVersion(real)
}
