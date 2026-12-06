package platform

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var cursorDirRE = regexp.MustCompile(`^(\d{4})\.(\d{1,2})\.(\d{1,2})-[0-9a-f]{5,}$`)

// DiscoverCursor looks for the real Cursor CLI in the place Cursor installs it,
// <home>/.local/share/cursor-agent/versions/<version>/cursor-agent, and returns
// the newest one whose --version really reads as a Cursor version. It never
// consults PATH, where a cursor-agent can be a different tool (Grok on the
// spike machine). It returns "" when nothing qualifies.
func DiscoverCursor(ctx context.Context, run Exec, home string, env []string) string {
	root := filepath.Join(home, ".local", "share", "cursor-agent", "versions")
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	type cand struct {
		key  [3]int
		path string
	}
	var cands []cand
	for _, e := range entries {
		m := cursorDirRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		p := filepath.Join(root, e.Name(), "cursor-agent")
		if st, err := os.Stat(p); err != nil || st.IsDir() || st.Mode()&0o111 == 0 {
			continue
		}
		var k [3]int
		for i := range k {
			k[i], _ = strconv.Atoi(m[i+1])
		}
		cands = append(cands, cand{k, p})
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i].key, cands[j].key
		for n := range a {
			if a[n] != b[n] {
				return a[n] > b[n]
			}
		}
		return cands[i].path > cands[j].path
	})
	for _, c := range cands {
		out, code, err := run(ctx, c.path, []string{"--version"}, env)
		if err != nil || code != 0 {
			continue
		}
		v := strings.TrimSpace(string(out))
		if i := strings.IndexByte(v, '\n'); i >= 0 {
			v = v[:i]
		}
		if cursorVersionRE.MatchString(v) {
			return c.path
		}
	}
	return ""
}
