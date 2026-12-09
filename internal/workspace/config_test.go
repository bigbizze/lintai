package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbizze/lintai/observe"
)

func TestWorkspaceConfigStrictSchemaAndResolution(t *testing.T) {
	root := t.TempDir()
	configPath := filepath.Join(root, "lintai.toml")
	contents := `[workspace]
exclude = ["tmp/**"]
include = ["dist/contracts/**"]
sources = ["generated/contracts.d.ts"]

[producers.ts]
implementation = "lintai.typescript"
files = "walk"
source_links = ""
`
	if err := os.WriteFile(configPath, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := LoadWorkspaceConfig(configPath, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Exclude) != 1 || config.Exclude[0] != "tmp/**" || len(config.Include) != 1 || config.Include[0] != "dist/contracts/**" ||
		len(config.Sources) != 1 || config.Sources[0] != "generated/contracts.d.ts" || config.Producers["ts"].Files != "walk" || len(config.Observations.Records()) == 0 {
		t.Fatalf("unexpected effective config: %+v", config)
	}
	invocationDir := t.TempDir()
	resolved, optional, err := ResolveConfigPath(root, invocationDir, "custom.toml")
	if err != nil || optional || resolved != filepath.Join(invocationDir, "custom.toml") {
		t.Fatalf("explicit config path was not invocation-relative: %q optional=%v err=%v", resolved, optional, err)
	}
	defaultPath, optional, err := ResolveConfigPath(root, t.TempDir(), "")
	if err != nil || !optional || defaultPath != filepath.Join(root, "lintai.toml") {
		t.Fatalf("default config path was not workspace-local: %q optional=%v err=%v", defaultPath, optional, err)
	}
	if _, err := LoadWorkspaceConfig(filepath.Join(root, "absent.toml"), true); err != nil {
		t.Fatalf("missing default config should select defaults: %v", err)
	}
	if _, err := LoadWorkspaceConfig(filepath.Join(root, "absent.toml"), false); err == nil {
		t.Fatal("explicitly named missing config was treated as defaults")
	}
	if err := os.WriteFile(configPath, []byte("[workspace]\nexclude = [\n  'tmp/**', # literal TOML string\n  \"dist/#literal/**\",\n]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	multiline, err := LoadWorkspaceConfig(configPath, false)
	if err != nil || len(multiline.Exclude) != 2 || multiline.Exclude[0] != "tmp/**" || multiline.Exclude[1] != "dist/#literal/**" {
		t.Fatalf("valid multiline TOML array or quoted comment marker failed: %+v err=%v", multiline, err)
	}
	for name, invalid := range map[string]string{
		"duplicate key":          "[workspace]\nexclude = []\nexclude = []\n",
		"empty array element":    "[workspace]\nexclude = [\"tmp/**\",,]\n",
		"missing array comma":    "[workspace]\nexclude = ['src/a.ts' 'src/b.ts']\n",
		"wrong value type":       "[workspace]\nexclude = \"tmp/**\"\n",
		"unknown workspace key":  "[workspace]\nextend = []\n",
		"incorrect key case":     "[workspace]\nEXCLUDE = []\n",
		"unknown producer key":   "[producers.ts]\nextra = \"value\"\n",
		"missing implementation": "[producers.catalog]\nfiles = \"walk\"\n",
		"empty producers":        "[producers]\n",
		"unknown table":          "[workspace.extra]\n",
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.WriteFile(configPath, []byte(invalid), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := LoadWorkspaceConfig(configPath, false)
			if err == nil {
				t.Fatal("invalid TOML configuration was accepted")
			}
			if want := map[string]string{
				"unknown workspace key": "unknown workspace key",
				"incorrect key case":    "unknown workspace key",
				"unknown producer key":  "unknown producer key",
				"unknown table":         "unsupported table",
			}[name]; want != "" && !strings.Contains(err.Error(), want) {
				t.Fatalf("error %q does not identify %s", err, want)
			}
		})
	}
}

func TestConfigObservationsCaptureBytesAndMissingDefault(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "lintai.toml")
	config, err := LoadWorkspaceConfig(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("[workspace]\nexclude = []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := config.Observations.Changed(context.Background(), observe.Full); err != nil || changed == nil {
		t.Fatalf("missing config creation: %v %v", changed, err)
	}
	config, err = LoadWorkspaceConfig(path, true)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := config.Observations.Changed(context.Background(), observe.Full); err != nil || changed != nil {
		t.Fatalf("unchanged config: %v %v", changed, err)
	}
	if err := os.WriteFile(path, []byte("[workspace]\nexclude = [\"a\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := config.Observations.Changed(context.Background(), observe.Full); err != nil || changed == nil {
		t.Fatalf("changed config: %v %v", changed, err)
	}
	other := filepath.Join(root, "other.toml")
	if err := os.WriteFile(other, []byte("[workspace]\nexclude = [\"a\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "selected.toml")
	if err := os.Symlink(path, alias); err != nil {
		t.Skip(err)
	}
	config, err = LoadWorkspaceConfig(alias, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatal(err)
	}
	if changed, err := config.Observations.Changed(context.Background(), observe.Full); err != nil || changed == nil {
		t.Fatalf("retargeted config alias: %v %v", changed, err)
	}
}

func TestRuleBuildConfiguration(t *testing.T) {
	var cfg WorkspaceConfig
	err := decodeWorkspaceTOML(`[rules]
entries = []
[rule."arch.layers"]
options = { enabled = true, layers = ["domain", "service"] }
[rule."arch.other"]
severity = "off"`, &cfg)
	if err != nil || cfg.Entries == nil || cfg.Rule["arch.layers"].Severity != "error" || cfg.Rule["arch.other"].Options == nil {
		t.Fatalf("parsed %+v: %v", cfg, err)
	}
}

func TestConfigLocations(t *testing.T) {
	type lookup struct {
		kind, id, argument string
		want               string // the text of the range; empty for no range
	}
	cases := []struct {
		name, contents string
		lookups        []lookup
		ranges         map[string]Range // ranges of non-ASCII text, by lookup argument
	}{
		{name: "inline options", contents: "[rule.\"a\"]\noptions = { writes = [{ file = \"x\", name = \"y\" }] }\n", lookups: []lookup{
			{"option", "a", "/writes/0", `{ file = "x", name = "y" }`}, {"option", "a", "/writes/0/name", `"y"`},
			{"rule", "a", "", `[rule."a"]`}, {"entry", "", "x", ""},
		}},
		{name: "options subtable with a multi-line array", contents: "[rule.\"a\".options]\nwrites = [\n  { file = \"}\" },\n  \"s]\", # comment ]\n]\n", lookups: []lookup{
			{"option", "a", "/writes/0", `{ file = "}" }`}, {"option", "a", "/writes/1", `"s]"`},
			{"option", "a", "/writes", "[\n  { file = \"}\" },\n  \"s]\", # comment ]\n]"},
			{"option", "a", "", `[rule."a".options]`}, {"rule", "a", "", `[rule."a".options]`},
		}},
		{name: "dotted keys", contents: "rule.\"a\".options.globs = [\"x\"]\n", lookups: []lookup{
			{"option", "a", "/globs/0", `"x"`}, {"option", "a", "/globs", `["x"]`},
			{"option", "a", "", `rule."a".options.globs = ["x"]`}, {"rule", "a", "", `rule."a".options.globs = ["x"]`},
		}},
		{name: "escaped keys", contents: "[rule.\"a\".options]\n\"a/b\" = 1\n\"c~d\" = 2\n", lookups: []lookup{
			{"option", "a", "/a~1b", "1"}, {"option", "a", "/c~0d", "2"},
		}},
		{name: "UTF-16 columns", contents: "[rule.\"a\".options]\nx = { \"é😀\" = 1, y = 2 }\n", lookups: []lookup{
			{"option", "a", "/x/y", "y"}, {"option", "a", "/x", "x"},
		}, ranges: map[string]Range{"/x/y": {2, 22, 2, 23}, "/x": {2, 5, 2, 25}}},
		{name: "longest existing prefix", contents: "[rule.\"a\".options]\nwrites = [\"s\"]\n", lookups: []lookup{
			{"option", "a", "/missing", `[rule."a".options]`}, {"option", "a", "/writes/3", `["s"]`}, {"option", "a", "/writes/0/x", `"s"`},
		}},
		{name: "rule tables", contents: "[rule.\"a\"]\nseverity = \"warning\"\n[rule.\"b\".options]\nx = 1\n", lookups: []lookup{
			{"option", "a", "/x", `[rule."a"]`}, {"rule", "b", "", `[rule."b".options]`},
			{"rule", "c", "", ""}, {"option", "c", "", ""},
		}},
		{name: "entries", contents: "[rules]\nentries = [\"one.ts\", \"two.ts\"]\n", lookups: []lookup{
			{"entry", "", "one.ts", `"one.ts"`}, {"entry", "", "two.ts", `"two.ts"`}, {"entry", "", "three.ts", "entries"},
		}},
		{name: "UTF-8 BOM", contents: "\xef\xbb\xbf[rule.\"a\".options]\nx = 1\n", lookups: []lookup{
			{"option", "a", "/x", "1"}, {"rule", "a", "", `[rule."a".options]`},
		}, ranges: map[string]Range{"/x": {2, 5, 2, 6}, "": {1, 1, 1, 19}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "lintai.toml")
			if err := os.WriteFile(path, []byte(tc.contents), 0o644); err != nil {
				t.Fatal(err)
			}
			config, err := LoadWorkspaceConfig(path, false)
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range tc.lookups {
				var got Range
				var found bool
				switch item.kind {
				case "option":
					got, found = config.Locations.Option(item.id, item.argument)
				case "rule":
					got, found = config.Locations.RuleTable(item.id)
				case "entry":
					got, found = config.Locations.Entry(item.argument)
				}
				want, ok := tc.ranges[item.argument]
				if !ok && item.want != "" {
					want = asciiRange(t, tc.contents, item.want)
				}
				if found != (item.want != "") || got != want {
					t.Errorf("%s(%q, %q) = %+v %v, want %+v", item.kind, item.id, item.argument, got, found, want)
				}
			}
		})
	}

	t.Run("position parser failure", func(t *testing.T) {
		locations := indexConfigLocations("lintai.toml", []byte("x = = 1\n"))
		if _, found := locations.Option("a", "/x"); found {
			t.Fatal("expected no option location on position parser failure")
		}
		if _, found := locations.RuleTable("a"); found {
			t.Fatal("expected no rule table location on position parser failure")
		}
	})

	t.Run("directory link", func(t *testing.T) {
		root := t.TempDir()
		real := filepath.Join(root, "real")
		if err := os.Mkdir(real, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(real, "lintai.toml"), []byte("[rule.\"a\"]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(root, "link")); err != nil {
			t.Skip(err)
		}
		config, err := LoadWorkspaceConfig(filepath.Join(root, "link", "lintai.toml"), false)
		if err != nil {
			t.Fatal(err)
		}
		physical, err := PhysicalPath(real)
		if err != nil {
			t.Fatal(err)
		}
		if want := filepath.Join(physical, "lintai.toml"); config.Locations.File != want {
			t.Fatalf("File = %q, want %q", config.Locations.File, want)
		}
	})
}

// asciiRange returns the range of the only occurrence of text in ASCII contents.
func asciiRange(t *testing.T, contents, text string) Range {
	t.Helper()
	if strings.Count(contents, text) != 1 {
		t.Fatalf("%q does not occur once in the test file", text)
	}
	position := func(offset int) (int, int) {
		before := contents[:offset]
		return strings.Count(before, "\n") + 1, offset - strings.LastIndex(before, "\n")
	}
	start := strings.Index(contents, text)
	startLine, startColumn := position(start)
	endLine, endColumn := position(start + len(text))
	return Range{startLine, startColumn, endLine, endColumn}
}
