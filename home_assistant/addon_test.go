// Package homeassistant holds checks on the Home Assistant add-ons. The
// supervisor validates a save against the schema, and the Configuration
// tab builds its form from the schema and the translations, so these
// files must agree with each other and with the bridge.
package homeassistant

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var addons = []string{"wyze_bridge", "wyze_bridge_edge"}

// edgeAddon tracks the dev branch, so it must map every env var the
// bridge reads. The stable add-on matches the last release.
const edgeAddon = "wyze_bridge_edge"

// notInAddon lists the env vars that the edge add-on does not expose.
var notInAddon = map[string]string{
	"BRIDGE_PORT":      "ingress_port and watchdog in config.yaml fix it at 5080",
	"GWELL_BINARY":     "the image sets the binary path",
	"GWELL_DUMP_DIR":   "developer capture of raw H.264",
	"SUPERVISOR_TOKEN": "the supervisor sets it",
}

type addon struct {
	name    string
	schema  map[string]any
	options map[string]any
	config  map[string]any // translations: configuration
	runSh   string
}

func loadAddon(t *testing.T, name string) addon {
	t.Helper()
	var cfg struct {
		Options map[string]any `yaml:"options"`
		Schema  map[string]any `yaml:"schema"`
	}
	readYAML(t, filepath.Join(name, "config.yaml"), &cfg)
	var tr struct {
		Configuration map[string]any `yaml:"configuration"`
	}
	readYAML(t, filepath.Join(name, "translations", "en.yaml"), &tr)
	run, err := os.ReadFile(filepath.Join(name, "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	return addon{name, cfg.Schema, cfg.Options, tr.Configuration, string(run)}
}

func readYAML(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// listElem returns the element schema of a list option.
func listElem(v any) (any, bool) {
	l, ok := v.([]any)
	if !ok || len(l) != 1 {
		return nil, false
	}
	return l[0], true
}

func join(path []string, key string) string {
	return strings.Join(append(append([]string{}, path...), key), ".")
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// The supervisor lets a save leave out a "type?" option only. A leaf
// without "?" is a field the user must fill in.
func TestSchemaLeavesAreOptional(t *testing.T) {
	for _, name := range addons {
		a := loadAddon(t, name)
		var walk func(schema map[string]any, path []string)
		walk = func(schema map[string]any, path []string) {
			for _, k := range sortedKeys(schema) {
				v := schema[k]
				if e, ok := listElem(v); ok {
					v = e
				}
				switch v := v.(type) {
				case map[string]any:
					walk(v, append(path, k))
				case string:
					if !strings.HasSuffix(v, "?") {
						t.Errorf("%s: schema.%s is %q; add \"?\"", name, join(path, k), v)
					}
				default:
					t.Errorf("%s: schema.%s has type %T", name, join(path, k), v)
				}
			}
		}
		walk(a.schema, nil)
	}
}

// The supervisor rejects a save that leaves out a dict option or a list
// of dicts ("Missing option"), even when every key in it is optional.
// The options defaults must hold each one, so an install that has saved
// options from an older version gets the new section on update.
func TestNestedOptionsHaveDefaults(t *testing.T) {
	for _, name := range addons {
		a := loadAddon(t, name)
		var walk func(schema, opts map[string]any, path []string)
		walk = func(schema, opts map[string]any, path []string) {
			for _, k := range sortedKeys(schema) {
				v := schema[k]
				if e, ok := listElem(v); ok {
					if elem, ok := e.(map[string]any); ok {
						if _, ok := opts[k].([]any); !ok {
							t.Errorf("%s: options.%s is missing; add %s: []", name, join(path, k), k)
						}
						checkElem(t, name, elem, append(path, k))
					}
					continue
				}
				sub, ok := v.(map[string]any)
				if !ok {
					continue
				}
				o, ok := opts[k].(map[string]any)
				if !ok {
					t.Errorf("%s: options.%s is missing; add %s: {}", name, join(path, k), k)
					o = map[string]any{}
				}
				walk(sub, o, append(path, k))
			}
		}
		walk(a.schema, a.options, nil)
	}
}

// sections are the schema's dicts and lists of dicts. The Configuration
// tab keeps the options it loaded before an add-on update, and a save
// that leaves out a section fails ("Missing option") until the page is
// loaded again. A new optional leaf in an existing section does not
// fail. So add new options as leaves; add a section here only when it
// must be one, and tell users to reload the page in the CHANGELOG.
var sections = []string{
	"alerts", "bridge", "camera", "camera.options", "debug", "filter",
	"go2rtc", "go2rtc.extra_streams", "gwell", "gwell.manual_ips",
	"location", "models", "models.overrides", "mqtt", "onvif", "record",
	"snapshot", "webhooks", "wyze",
}

func TestSectionsArePinned(t *testing.T) {
	pinned := map[string]bool{}
	for _, s := range sections {
		pinned[s] = true
	}
	for _, name := range addons {
		a := loadAddon(t, name)
		got := map[string]bool{}
		var walk func(schema map[string]any, path []string)
		walk = func(schema map[string]any, path []string) {
			for _, k := range sortedKeys(schema) {
				v := schema[k]
				if e, ok := listElem(v); ok {
					v = e
				}
				if sub, ok := v.(map[string]any); ok {
					got[join(path, k)] = true
					walk(sub, append(path, k))
				}
			}
		}
		walk(a.schema, nil)
		for s := range got {
			if !pinned[s] {
				t.Errorf("%s: schema.%s is a new section; a stale Configuration tab cannot save without it. Make it a leaf in an existing section, or add it to sections (see the comment)", name, s)
			}
		}
		if name == edgeAddon {
			for _, s := range sections {
				if !got[s] {
					t.Errorf("%s: section %s is pinned but not in the schema; remove it from sections", name, s)
				}
			}
		}
	}
}

// checkElem rejects a dict or a list of dicts in a list element: a new
// element in the form has no default for it.
func checkElem(t *testing.T, name string, elem map[string]any, path []string) {
	t.Helper()
	for _, k := range sortedKeys(elem) {
		v := elem[k]
		if e, ok := listElem(v); ok {
			v = e
		}
		if _, ok := v.(map[string]any); ok {
			t.Errorf("%s: schema.%s is a dict in a list element", name, join(path, k))
		}
	}
}

// The supervisor drops an option that the schema does not know.
func TestOptionsAreInSchema(t *testing.T) {
	for _, name := range addons {
		a := loadAddon(t, name)
		var walk func(opts, schema map[string]any, path []string)
		walk = func(opts, schema map[string]any, path []string) {
			for _, k := range sortedKeys(opts) {
				s, ok := schema[k]
				if !ok {
					t.Errorf("%s: options.%s is not in the schema", name, join(path, k))
					continue
				}
				if o, ok := opts[k].(map[string]any); ok {
					if sub, ok := s.(map[string]any); ok {
						walk(o, sub, append(path, k))
					}
				}
			}
		}
		walk(a.options, a.schema, nil)
	}
}

// The form finds the label of a nested option at
// configuration.<option>.fields.<key>; without one it shows the raw key.
func TestEveryOptionHasATranslation(t *testing.T) {
	for _, name := range addons {
		a := loadAddon(t, name)
		var walk func(schema, tr map[string]any, path []string)
		walk = func(schema, tr map[string]any, path []string) {
			for _, k := range sortedKeys(schema) {
				entry, _ := tr[k].(map[string]any)
				if n, _ := entry["name"].(string); n == "" {
					t.Errorf("%s: translations: configuration.%s has no name", name, strings.Join(append(trPath(path), k), "."))
				}
				v := schema[k]
				if e, ok := listElem(v); ok {
					v = e
				}
				if sub, ok := v.(map[string]any); ok {
					fields, _ := entry["fields"].(map[string]any)
					walk(sub, fields, append(path, k))
				}
			}
			for _, k := range sortedKeys(tr) {
				if _, ok := schema[k]; !ok {
					t.Errorf("%s: translations: configuration.%s is not in the schema", name, strings.Join(append(trPath(path), k), "."))
				}
			}
		}
		walk(a.schema, a.config, nil)
	}
}

func trPath(path []string) []string {
	var out []string
	for _, p := range path {
		out = append(out, p, "fields")
	}
	return out
}

// run.sh must read each option, or the form sets a value that does
// nothing.
func TestRunShReadsEveryOption(t *testing.T) {
	for _, name := range addons {
		a := loadAddon(t, name)
		for _, k := range sortedKeys(a.schema) {
			sub, ok := a.schema[k].(map[string]any)
			if !ok {
				t.Errorf("%s: schema.%s is not a section", name, k)
				continue
			}
			for _, f := range sortedKeys(sub) {
				dotted := k + "." + f
				if !strings.Contains(a.runSh, "'"+dotted+"'") && !strings.Contains(a.runSh, "."+dotted) {
					t.Errorf("%s: run.sh does not read %s", name, dotted)
				}
				e, ok := listElem(sub[f])
				if !ok {
					continue
				}
				elem, ok := e.(map[string]any)
				if !ok {
					continue
				}
				for _, ek := range sortedKeys(elem) {
					if !strings.Contains(a.runSh, "."+ek) && !strings.Contains(a.runSh, `"`+ek+`"`) {
						t.Errorf("%s: run.sh does not read %s[].%s", name, dotted, ek)
					}
				}
			}
		}
	}
}

// Each env var that the bridge reads is in the edge add-on, or in
// notInAddon with the reason.
func TestEdgeAddonMapsEveryEnvVar(t *testing.T) {
	a := loadAddon(t, edgeAddon)
	vars, prefixes := bridgeEnvVars(t)
	for _, v := range vars {
		if _, ok := notInAddon[v]; ok {
			continue
		}
		if !regexp.MustCompile(`\b` + v + `\b`).MatchString(a.runSh) {
			t.Errorf("%s: run.sh does not export %s; map an option to it or add it to notInAddon", edgeAddon, v)
		}
	}
	for v := range notInAddon {
		found := false
		for _, have := range vars {
			found = found || have == v
		}
		if !found {
			t.Errorf("notInAddon has %s, which the bridge does not read", v)
		}
	}
	for _, p := range prefixes {
		key := strings.TrimSuffix(p, "_")
		if !regexp.MustCompile(`\b` + key + `:`).MatchString(a.runSh) {
			t.Errorf("%s: run.sh camera.options does not give %s<NAME>", edgeAddon, p)
		}
	}
}

func TestEdgeAddonCameraMapConfig(t *testing.T) {
	a := loadAddon(t, edgeAddon)
	camera, ok := a.schema["camera"].(map[string]any)
	if !ok || camera["camera_map_config"] != "str?" {
		t.Fatal("camera.camera_map_config must be an optional string")
	}
	if !regexp.MustCompile(`(?m)^export_opt\s+'camera\.camera_map_config'\s+CAMERA_MAP_CONFIG\s*$`).MatchString(a.runSh) {
		t.Error("camera.camera_map_config must map to CAMERA_MAP_CONFIG")
	}
}

// envReaders are the config helpers whose first argument is an env var.
var envReaders = map[string]bool{
	"env": true, "envBool": true, "envInt": true, "envFloat": true,
	"envList": true, "envDuration": true, "envSeconds": true,
	"secret": true, "secretWithAlias": true, "Getenv": true, "LookupEnv": true,
}

// bridgeEnvVars returns the env vars that the bridge reads by name, and
// the per-camera prefixes such as QUALITY_.
func bridgeEnvVars(t *testing.T) (vars, prefixes []string) {
	t.Helper()
	seen := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range []string{"../internal", "../cmd/wyze-bridge"} {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.CallExpr:
					if len(n.Args) == 0 || !envReaders[calleeName(n.Fun)] {
						return true
					}
					if s, ok := stringLit(n.Args[0]); ok && !seen[s] {
						seen[s] = true
						vars = append(vars, s)
					}
				case *ast.FuncDecl:
					if n.Name.Name == "loadCamOverrides" {
						prefixes = append(prefixes, camPrefixes(n)...)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(vars) == 0 || len(prefixes) == 0 {
		t.Fatalf("found %d env vars and %d prefixes; the parse is broken", len(vars), len(prefixes))
	}
	sort.Strings(vars)
	return vars, prefixes
}

func calleeName(fun ast.Expr) string {
	switch f := fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

func stringLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// camPrefixes returns the strings of the []string literal in fn whose
// items all end in "_".
func camPrefixes(fn *ast.FuncDecl) []string {
	var out []string
	ast.Inspect(fn, func(n ast.Node) bool {
		cl, ok := n.(*ast.CompositeLit)
		if !ok || len(cl.Elts) == 0 {
			return true
		}
		var items []string
		for _, e := range cl.Elts {
			s, ok := stringLit(e)
			if !ok || !strings.HasSuffix(s, "_") {
				return true
			}
			items = append(items, s)
		}
		out = items
		return false
	})
	return out
}

// HA offers the version in the stable config.yaml on dev to each stable
// user, so it changes only in the release commit, with finished notes.
func TestStableVersionHasReleaseNotes(t *testing.T) {
	var cfg struct {
		Version string `yaml:"version"`
	}
	readYAML(t, filepath.Join("wyze_bridge", "config.yaml"), &cfg)
	log, err := os.ReadFile(filepath.Join("wyze_bridge", "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	sections := strings.Split(string(log), "\n## ")
	if len(sections) < 2 {
		t.Fatal("stable CHANGELOG.md has no section")
	}
	heading, notes, _ := strings.Cut(sections[1], "\n")
	if heading != cfg.Version {
		t.Errorf("stable version is %s, but the top CHANGELOG section is %s", cfg.Version, heading)
	}
	if !strings.Contains(notes, "go2rtc fork pin") {
		t.Errorf("stable CHANGELOG section %s has no go2rtc fork pin line: change the stable version only in the release commit", heading)
	}
}
