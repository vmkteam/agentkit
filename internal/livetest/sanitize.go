package livetest

import (
	"bytes"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Placeholders of the machine in a record.
const (
	homeHolder = "$HOME"
	tempHolder = "$TMPDIR"
	userHolder = "user"
	hostHolder = "host"
)

// Sanitizer takes the machine out of a record: the home and temp directories,
// the user and the host names. A harness that lists the machine's own
// configuration in its output — Claude Code's plugins and skills — is cut by
// Line first.
type Sanitizer struct {
	// Line rewrites one line before the machine names go, and drops it by
	// returning nil; a nil Line keeps every line as it is.
	Line func(line []byte) []byte

	paths *strings.Replacer
	names []name
}

// name is a machine name and its placeholder.
type name struct {
	re     *regexp.Regexp
	holder string
}

// NewSanitizer takes the names of this machine.
func NewSanitizer() *Sanitizer {
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	var userName string
	if u, err := user.Current(); err == nil {
		userName = u.Username
	}

	return newSanitizer(home, os.TempDir(), userName, host)
}

// newSanitizer replaces the longest paths first: a temp directory may lie in
// the home directory, and a path resolved through a symlink (/private/var on
// macOS) is longer than the one the process was given. A path also comes
// escaped into one file name, as Claude Code names the directories of its
// projects and tasks: /private/var/folders/x_y/T → -private-var-folders-x-y-T.
func newSanitizer(home, temp, userName, host string) *Sanitizer {
	type pair struct{ from, to string }
	var pairs []pair
	addPath := func(p, holder string) {
		p = strings.TrimSuffix(p, string(filepath.Separator))
		if p == "" || p == string(filepath.Separator) {
			return
		}
		paths := []string{p}
		if resolved, err := filepath.EvalSymlinks(p); err == nil && resolved != p {
			paths = append(paths, resolved)
		}
		for _, p := range paths {
			pairs = append(pairs, pair{p, holder}, pair{escapePath(p), escapePath(holder)})
		}
	}
	addPath(temp, tempHolder)
	addPath(home, homeHolder)
	slices.SortStableFunc(pairs, func(a, b pair) int { return len(b.from) - len(a.from) })

	olds := make([]string, 0, 2*len(pairs))
	for _, p := range pairs {
		olds = append(olds, p.from, p.to)
	}
	s := &Sanitizer{paths: strings.NewReplacer(olds...)}

	// A name is replaced as a whole word only: a short user name would
	// otherwise eat into ordinary words.
	add := func(v, holder string) {
		if v != "" {
			s.names = append(s.names, name{regexp.MustCompile(`\b` + regexp.QuoteMeta(v) + `\b`), holder})
		}
	}
	add(host, hostHolder)
	add(strings.Split(host, ".")[0], hostHolder)
	add(userName, userHolder)

	return s
}

var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// escapePath is p as one file name: every character but a letter or a digit
// is a dash.
func escapePath(p string) string {
	return notAlnum.ReplaceAllLiteralString(p, "-")
}

var (
	// cfRay is the ray of a Cloudflare answer, whose suffix is the point of
	// presence — the city of the machine.
	cfRay = regexp.MustCompile(`(cf-ray: [0-9a-f]+)-[A-Z]{3}\b`)
	// requestID is the id of a request in a provider's error: the provider
	// ties it to the account of the key.
	requestID = regexp.MustCompile(`(?i)(request[ _]id:?\s*)(req_)?[0-9a-f][0-9a-f-]{15,}`)
	// providerID is the id of a request or a response wherever it stands, a
	// field of the stream or of a hook: Anthropic's req_, OpenAI's resp_.
	providerID = regexp.MustCompile(`\b(req|resp)_[0-9A-Za-z]{16,}`)
	// signature is the provider's seal of a thinking block: opaque to all but
	// the provider, so what it holds cannot be checked.
	signature = regexp.MustCompile(`("signature":")[^"]{32,}"`)
)

// String is s without the machine.
func (s *Sanitizer) String(v string) string {
	v = s.paths.Replace(v)
	v = cfRay.ReplaceAllString(v, "${1}-XXX")
	v = requestID.ReplaceAllString(v, "${1}${2}0")
	v = providerID.ReplaceAllString(v, "${1}_0")
	v = signature.ReplaceAllString(v, `${1}0"`)
	for _, n := range s.names {
		v = n.re.ReplaceAllLiteralString(v, n.holder)
	}

	return v
}

// Lines is the output without the machine, line by line through Line first.
func (s *Sanitizer) Lines(out []byte) []byte {
	var b bytes.Buffer
	for line := range bytes.Lines(out) {
		body := bytes.TrimSuffix(line, []byte("\n"))
		if s.Line != nil {
			if body = s.Line(body); body == nil { // a line not to keep
				continue
			}
		}
		b.WriteString(s.String(string(body)))
		if bytes.HasSuffix(line, []byte("\n")) {
			b.WriteByte('\n')
		}
	}

	return b.Bytes()
}

// field is a field of a record replaced in the text of its line, so that the
// order of the keys stays as the harness wrote it.
type field struct {
	re   *regexp.Regexp
	repl string
}

// replaceFields replaces the fields fs in line.
func replaceFields(line []byte, fs []field) []byte {
	for _, f := range fs {
		line = f.re.ReplaceAll(line, []byte(f.repl))
	}

	return line
}
