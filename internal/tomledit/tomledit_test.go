package tomledit

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var url = Edit{Path: []string{"mcp_servers", "docs", "url"}, Value: String("http://docs/mcp")}

func TestApply(t *testing.T) {
	const src = `# my config
model = "gpt-6-sol"

[mcp_servers.search] # the search
url = "http://search/mcp"

[mcp_servers.docs]
url = "http://old/mcp"
http_headers = { "X-Trace" = "1" }
startup_timeout_sec = 20

[[profiles]]
name = "x"
`
	edits := []Edit{
		url,
		{Path: []string{"mcp_servers", "docs", "http_headers"}, Value: Inline(map[string]string{"X-Project": "app", "X-Trace": "1"})},
		{Path: []string{"mcp_servers", "docs", "default_tools_approval_mode"}, Value: String("approve")},
		{Path: []string{"tools", "web_search", "enabled"}, Value: "false"},
	}
	out, err := Apply(src, edits...)
	require.NoError(t, err)
	assert.Equal(t, `# my config
model = "gpt-6-sol"

[mcp_servers.search] # the search
url = "http://search/mcp"

[mcp_servers.docs]
url = "http://docs/mcp"
http_headers = { "X-Project" = "app", "X-Trace" = "1" }
startup_timeout_sec = 20
default_tools_approval_mode = "approve"

[[profiles]]
name = "x"

[tools.web_search]
enabled = false
`, out, "a key in place, a new one after the last key of its table, a new table at the end")

	again, err := Apply(out, edits...)
	require.NoError(t, err)
	assert.Equal(t, out, again, "again — the same")
}

func TestApplyTopLevel(t *testing.T) {
	fallback := Edit{Path: []string{"project_doc_fallback_filenames"}, Value: must(Literal([]string{"README.md", "CLAUDE.md"}))}
	tests := []struct{ name, src, want string }{
		{"a multi-line array whole, a bracket in a comment no bracket",
			"project_doc_fallback_filenames = [\n  \"README.md\", # see [docs\n]\nmodel = \"o3\"\n\n[x]\na = 1\n",
			"project_doc_fallback_filenames = [\"README.md\", \"CLAUDE.md\"]\nmodel = \"o3\"\n\n[x]\na = 1\n"},
		{"after the last key, before the first table",
			"model = \"o3\"\n\n[x]\na = 1\n",
			"model = \"o3\"\nproject_doc_fallback_filenames = [\"README.md\", \"CLAUDE.md\"]\n\n[x]\na = 1\n"},
		{"no keys before the first table: a blank line apart",
			"[x]\na = 1\n",
			"project_doc_fallback_filenames = [\"README.md\", \"CLAUDE.md\"]\n\n[x]\na = 1\n"},
		{"an empty file", "", "project_doc_fallback_filenames = [\"README.md\", \"CLAUDE.md\"]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Apply(tt.src, fallback)
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

// TestApplyKeeps checks that what is no header or key is not read as one.
func TestApplyKeeps(t *testing.T) {
	tests := []struct{ name, src string }{
		{"a header in a multi-line string", "developer_instructions = \"\"\"\nBe brief.\n[mcp_servers.docs]\nurl = 1\n\"\"\"\n"},
		{"a header in a literal multi-line string", "developer_instructions = '''\n[mcp_servers.docs]\n'''\n"},
		{"escaped quotes in a multi-line string", "developer_instructions = \"\"\"\nsay \\\"\"\" [x]\n\"\"\"\nmodel = \"o3\"\n"},
		{"a bracket in a comment of a one-line array", "names = [\"README.md\"] # [wip\nmodel = \"o3\"\n"},
		{"a bracket in a string of an inline table", "[mcp_servers.docs]\nhttp_headers = { \"X\" = \"[beta\" }\nstartup_timeout_sec = 30\n"},
		{"an array of arrays", "matrix = [\n  [1, 2],\n  [3, 4],\n]\nmodel = \"o3\"\n"},
		{"a subtable", "[mcp_servers.docs]\nurl = \"x\"\n\n[mcp_servers.docs.env]\nX = \"1\"\n"},
		{"a key in single quotes", "[mcp_servers.docs]\n'url' = \"x\"\n"},
		{"a header with spaces and quotes", "[ mcp_servers . \"docs\" ] # c\nurl = \"x\"\n"},
		{"a dot in quotes is another table", "[\"mcp_servers.docs\"]\nurl = \"x\"\n"},
		{"BOM", "\ufeffmodel = \"o3\"\n[mcp_servers.docs]\nurl = \"x\"\n"},
		{"CRLF", "model = \"o3\"\r\n\r\n[mcp_servers.docs]\r\nurl = \"x\"\r\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Apply(tt.src, url, Edit{Path: []string{"sandbox_workspace_write", "network_access"}, Value: "true"})
			require.NoError(t, err) // the meaning beyond the edits is checked by Apply
			v := must(Parse(out))
			assert.Equal(t, "http://docs/mcp", Get(v, "mcp_servers", "docs", "url"))
			assert.Equal(t, true, Get(v, "sandbox_workspace_write", "network_access"))
			assert.Equal(t, strings.HasPrefix(tt.src, bom), strings.HasPrefix(out, bom), "the BOM where it was")
			assert.Equal(t, strings.Count(tt.src, "\r\n") > 0, strings.Count(out, "\n") == strings.Count(out, "\r\n"), "the line ends as they were")
		})
	}
}

func TestApplyPaths(t *testing.T) {
	trust := Edit{Path: []string{"projects", "/home/dev/my project.v2", "trust_level"}, Value: String("trusted")}
	out, err := Apply("[projects.\"/home/dev/other\"]\ntrust_level = \"untrusted\"\n", trust)
	require.NoError(t, err)
	assert.Equal(t, "[projects.\"/home/dev/other\"]\ntrust_level = \"untrusted\"\n\n[projects.\"/home/dev/my project.v2\"]\ntrust_level = \"trusted\"\n", out)

	again, err := Apply(out, Edit{Path: trust.Path, Value: String("untrusted")})
	require.NoError(t, err)
	assert.Contains(t, again, "[projects.\"/home/dev/my project.v2\"]\ntrust_level = \"untrusted\"\n", "a quoted header is found again")

	t.Run("escapes in a quoted name", func(t *testing.T) {
		out, err := Apply("[a.\"x\\\"y\"]\nk = 1\n", Edit{Path: []string{"a", `x"y`, "k"}, Value: "2"})
		require.NoError(t, err)
		assert.Equal(t, "[a.\"x\\\"y\"]\nk = 2\n", out)
	})
}

func TestApplyRemove(t *testing.T) {
	const src = `model = "o3"

[mcp_servers.docs]
url = "http://docs/mcp"
args = [
  "a",
]

[mcp_servers.docs.env]
X = "1"

[[mcp_servers.docs.tools]]
name = "t"

[mcp_servers.search]
url = "http://search/mcp"
`
	tests := []struct {
		name string
		path []string
		want string
	}{
		{"a multi-line key", []string{"mcp_servers", "docs", "args"}, `model = "o3"

[mcp_servers.docs]
url = "http://docs/mcp"

[mcp_servers.docs.env]
X = "1"

[[mcp_servers.docs.tools]]
name = "t"

[mcp_servers.search]
url = "http://search/mcp"
`},
		{"a table with its subtables and arrays", []string{"mcp_servers", "docs"}, `model = "o3"

[mcp_servers.search]
url = "http://search/mcp"
`},
		{"the last table: no blank lines left", []string{"mcp_servers", "search"}, strings.TrimSuffix(src, "\n[mcp_servers.search]\nurl = \"http://search/mcp\"\n")},
		{"a top-level key", []string{"model"}, strings.TrimPrefix(src, "model = \"o3\"\n")},
		{"a key not there", []string{"mcp_servers", "none"}, src},
		{"a table not there", []string{"nothing", "here"}, src},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Apply(src, Edit{Path: tt.path})
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}

	t.Run("the comments of tables", func(t *testing.T) {
		tests := []struct{ name, src, want string }{
			{"the comment of the next table stays",
				"model = \"o3\"\n\n[mcp_servers.a]\nurl = \"x\"\n\n# The search server, keep it\n[mcp_servers.b]\nurl = \"y\"\n",
				"model = \"o3\"\n\n# The search server, keep it\n[mcp_servers.b]\nurl = \"y\"\n"},
			{"the comment of the table goes with it, a comment apart from the next stays with the table",
				"model = \"o3\"\n\n# about a\n[mcp_servers.a]\nurl = \"x\"\n# url = \"old\"\n\n[mcp_servers.b]\nurl = \"y\"\n",
				"model = \"o3\"\n\n[mcp_servers.b]\nurl = \"y\"\n"},
			{"the comment of a subtable goes, of the next stays",
				"[mcp_servers.a]\nurl = \"x\"\n\n# env of a\n[mcp_servers.a.env]\nX = \"1\"\n# about b\n[mcp_servers.b]\nurl = \"y\"\n",
				"# about b\n[mcp_servers.b]\nurl = \"y\"\n"},
			{"the comment that heads the file stays",
				"# My config\n[mcp_servers.a]\nurl = \"x\"\n",
				"# My config\n"},
			{"a comment between the tables, of neither, stays",
				"[mcp_servers.a]\nurl = \"x\"\n# old\n\n# --- mine ---\n\n# about b\n[mcp_servers.b]\nurl = \"y\"\n",
				"# --- mine ---\n\n# about b\n[mcp_servers.b]\nurl = \"y\"\n"},
			{"such a comment at the end of the file stays",
				"model = \"o3\"\n\n[mcp_servers.a]\nargs = [\n  \"x\",\n]\n\n# the end\n\n",
				"model = \"o3\"\n\n# the end\n"},
			{"such a comment after a subtable stays, the comment of the subtable goes",
				"[mcp_servers.a]\nurl = \"x\"\n\n# mine\n\n# env of a\n[mcp_servers.a.env]\nX = \"1\"\n\n# mine too\n\n[mcp_servers.b]\nurl = \"y\"\n",
				"# mine\n\n# mine too\n\n[mcp_servers.b]\nurl = \"y\"\n"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				out, err := Apply(tt.src, Edit{Path: []string{"mcp_servers", "a"}})
				require.NoError(t, err)
				assert.Equal(t, tt.want, out)
			})
		}
	})

	t.Run("an inline table of a server", func(t *testing.T) {
		out, err := Apply("[mcp_servers]\ndocs = { url = \"x\" }\nsearch = { url = \"y\" }\n", Edit{Path: []string{"mcp_servers", "docs"}})
		require.NoError(t, err)
		assert.Equal(t, "[mcp_servers]\nsearch = { url = \"y\" }\n", out)
	})
}

func TestApplySetOverTable(t *testing.T) {
	src := "[mcp_servers.docs]\nurl = \"x\"\n\n[mcp_servers.docs.env]\nX = \"1\"\n\n# about other\n[other]\na = 1\n"
	out, err := Apply(src, Edit{Path: []string{"mcp_servers", "docs", "env"}, Value: Inline(map[string]string{"Y": "2"})})
	require.NoError(t, err)
	assert.Equal(t, "[mcp_servers.docs]\nurl = \"x\"\nenv = { \"Y\" = \"2\" }\n\n# about other\n[other]\na = 1\n", out, "a subtable gives way to the key")

	out, err = Apply("[mcp_servers.docs.env]\nX = \"1\"\n", Edit{Path: []string{"mcp_servers", "docs", "env"}, Value: Inline(map[string]string{"Y": "2"})})
	require.NoError(t, err)
	assert.Equal(t, "[mcp_servers.docs]\nenv = { \"Y\" = \"2\" }\n", out, "a table only implied by its subtable")
}

func TestApplyValueLine(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"a comment after the value stays", "model = \"o3\" # my favourite\n", "model = \"gpt\" # my favourite\n"},
		{"the indent stays", "[t]\n  model = \"o3\"\t# x\n", "[t]\n  model = \"gpt\"\t# x\n"},
		{"a # in a string is no comment", "model = \"o#3\" # a\n", "model = \"gpt\" # a\n"},
		{"a # in a quoted key", "\"model\" = 'o#3'\n", "model = \"gpt\"\n"},
		{"CRLF", "model = \"o3\" # a\r\n", "model = \"gpt\" # a\r\n"},
		{"a multi-line value is replaced whole", "model = \"\"\"o3\n\"\"\" # a\n", "model = \"gpt\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := []string{"model"}
			if strings.HasPrefix(tt.src, "[t]") {
				path = []string{"t", "model"}
			}
			out, err := Apply(tt.src, Edit{Path: path, Value: String("gpt")})
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

// TestApplyNoNewline edits a text whose last line does not end: with CRLF
// the edit must not leave a lone CR there, which is no TOML.
func TestApplyNoNewline(t *testing.T) {
	tests := []struct {
		name, src string
		edit      Edit
		want      string
	}{
		{"CRLF: the last line replaced", "a = 1\r\nb = 2", Edit{[]string{"b"}, "3"}, "a = 1\r\nb = 3"},
		{"CRLF: a key after the last line", "a = 1\r\nb = 2", Edit{[]string{"c"}, "3"}, "a = 1\r\nb = 2\r\nc = 3"},
		{"CRLF: a key of the last table", "[t]\r\na = 1", Edit{[]string{"t", "c"}, "3"}, "[t]\r\na = 1\r\nc = 3"},
		{"CRLF: a new table", "a = 1\r\nb = 2", Edit{[]string{"t", "c"}, "3"}, "a = 1\r\nb = 2\r\n\r\n[t]\r\nc = 3\r\n"},
		{"CRLF: the last line removed", "a = 1\r\nb = 2", Edit{[]string{"b"}, ""}, "a = 1"},
		{"CRLF: a table in the last lines removed", "a = 1\r\n[t]\r\nb = 2", Edit{[]string{"t"}, ""}, "a = 1\r\n"},
		{"LF: a key after the last line", "a = 1\nb = 2", Edit{[]string{"c"}, "3"}, "a = 1\nb = 2\nc = 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Apply(tt.src, tt.edit)
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

func TestApplyFileHead(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"under the comment that heads the file", "# My config\n\n[t]\na = 1\n", "# My config\n\nmodel = \"x\"\n\n[t]\na = 1\n"},
		{"a comment of the first table stays with it", "# about t\n[t]\na = 1\n", "model = \"x\"\n\n# about t\n[t]\na = 1\n"},
		{"a file of a comment alone", "# My config\n", "# My config\nmodel = \"x\"\n"},
		{"an empty file", "", "model = \"x\"\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := Apply(tt.src, Edit{Path: []string{"model"}, Value: String("x")})
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

func TestApplyRemoveLast(t *testing.T) {
	out, err := Apply("model = \"o3\"\n\n[mcp_servers.a]\nurl = \"x\"\n", Edit{Path: []string{"mcp_servers", "a"}})
	require.NoError(t, err, "the last server leaves no empty mcp_servers behind: it meant nothing")
	assert.Equal(t, "model = \"o3\"\n", out)
}

func TestApplyNaN(t *testing.T) {
	out, err := Apply("x = nan\ny = [nan]\n[[t]]\nz = nan\n", Edit{Path: []string{"model"}, Value: String("o3")})
	require.NoError(t, err, "NaN is not equal to itself, the documents are")
	assert.Equal(t, "x = nan\ny = [nan]\nmodel = \"o3\"\n[[t]]\nz = nan\n", out)
}

func TestBare(t *testing.T) {
	for key, want := range map[string]bool{"a-b_C9": true, "": false, "a.b": false, "a b": false, "ключ": false} {
		assert.Equal(t, want, Bare(key), key)
	}
}

func TestApplyErrors(t *testing.T) {
	t.Run("does not fit as written: ErrMerge, not a file spoiled", func(t *testing.T) {
		tests := []struct{ name, src string }{
			{"the table is an inline table", "[mcp_servers]\ndocs = { url = \"x\" }\n"},
			{"the table is dotted keys", "mcp_servers.docs.url = \"x\"\n"},
			{"the table is dotted keys in its parent", "[mcp_servers]\ndocs.url = \"x\"\n"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, err := Apply(tt.src, url)
				require.ErrorIs(t, err, ErrMerge)
			})
		}

		_, err := Apply("[mcp_servers]\ndocs.url = \"x\"\n", Edit{Path: []string{"mcp_servers", "docs"}})
		require.ErrorIs(t, err, ErrMerge, "a removal too")
	})

	t.Run("no TOML, no literal, no key", func(t *testing.T) {
		_, err := Apply("model = ", url)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrMerge)

		_, err = Apply("", Edit{Path: []string{"model"}, Value: "o3"})
		require.ErrorContains(t, err, "model: ", "a value without quotes is no literal")

		_, err = Apply("", Edit{Value: "1"})
		require.Error(t, err)
	})
}

func TestLiteral(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"a string", "a\"b\\c\nd\te", `"a\"b\\c\nd\te"`},
		{"a bool", true, "true"},
		{"an int", 30, "30"},
		{"an int64", int64(-7), "-7"},
		{"strings", []string{"a", "b c"}, `["a", "b c"]`},
		{"no strings", []string(nil), `[]`},
		{"a map: keys in order", map[string]string{"X-B": "2", "X-A": "1"}, `{ "X-A" = "1", "X-B" = "2" }`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Literal(tt.in)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			v := must(Parse("v = " + got))
			assert.NotNil(t, v["v"], "reads back")
		})
	}

	_, err := Literal(1.5)
	require.Error(t, err)
}

func TestString(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"plain", "be brief", `"be brief"`},
		{"quotes and backslashes", `say "a\b"`, `"say \"a\\b\""`},
		{"line breaks and tabs", "a\nb\tc\r", `"a\nb\tc\r"`},
		{"control characters", "a\x01b\x1fc", `"a\u0001b\u001fc"`},
		{"DEL, which JSON leaves as is", "a\x7fb", `"a\u007fb"`},
		{"no HTML escapes", "<a & b>", `"<a & b>"`},
		{"text of any language", "ответ — 4", `"ответ — 4"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, String(tt.in))
			assert.Equal(t, tt.in, must(Parse("s = " + String(tt.in)))["s"], "reads back the same")
		})
	}
}

func TestName(t *testing.T) {
	assert.Equal(t, `mcp_servers.docs-2`, Name([]string{"mcp_servers", "docs-2"}))
	assert.Equal(t, `projects."/home/dev/a.b"`, Name([]string{"projects", "/home/dev/a.b"}))
	assert.Equal(t, `""`, Name([]string{""}))
}

func TestGet(t *testing.T) {
	v := must(Parse("s = \"x\"\n[t]\nk = \"v\"\n"))
	assert.Equal(t, "v", Get(v, "t", "k"))
	assert.Nil(t, Get(v, "t", "none"))
	assert.Nil(t, Get(v, "s", "k"), "a path through no table")
	assert.Equal(t, v, Get(v), "no path — the whole")
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}

	return v
}
