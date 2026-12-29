package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The repository is public, so fixtures use reserved example domains. Every
// domain outside this list fails the build.
var publicDomains = map[string]bool{
	"example.com":           true,
	"example.net":           true,
	"example.org":           true,
	"domrobot.com":          true,
	"fd0.sh":                true,
	"github.com":            true,
	"githubusercontent.com": true,
	"golang.org":            true,
	"inwx.com":              true,
	"inwx.de":               true,
	"k2b.dev":               true,
	"letsencrypt.org":       true,
	"sigstore.dev":          true,
}

// "info" is missing on purpose: it would match API methods like nameserver.info.
var domainPattern = regexp.MustCompile(
	`(?i)\b([a-z0-9_-]+\.)+(com|net|org|de|at|ch|eu|biz|dev|io|cloud|sh)\b`,
)

func TestTrackedFilesUseOnlyPublicDomains(t *testing.T) {
	t.Parallel()

	root := ".."
	output, err := exec.Command("git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Skipf("not a Git checkout: %v", err)
	}
	for _, path := range strings.Split(strings.TrimRight(string(output), "\x00"), "\x00") {
		if strings.HasSuffix(path, "bun.lock") {
			continue
		}
		content, err := os.ReadFile(filepath.Join(root, path))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(content), "\n") {
			for _, match := range domainPattern.FindAllString(line, -1) {
				if !allowedDomain(strings.ToLower(match)) {
					t.Errorf("%s: %q is not a reserved example or project domain", path, match)
				}
			}
		}
	}
}

func allowedDomain(name string) bool {
	labels := strings.Split(name, ".")
	domain := strings.Join(labels[len(labels)-2:], ".")
	// install.sh and similar script names are files, not domains.
	return publicDomains[domain] || name == "install.sh"
}
