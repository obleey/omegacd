package importer

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/getsops/sops/v3/keyservice"
	sopsdotenv "github.com/getsops/sops/v3/stores/dotenv"

	"github.com/obleey/omegacd/internal/appdef"
	"github.com/obleey/omegacd/internal/config"
	"github.com/obleey/omegacd/internal/domain"
	"github.com/obleey/omegacd/internal/secrets"
)

// Issue #9: what a stack references beside its folder is handled as it would be inside it, its copy going into the
// Application without the ../ (Q323, Q324).
func TestImportBesideTheStack(t *testing.T) {
	d, sh := "/srv/stacks/app", "/srv/stacks/shared"
	h := &fakeHost{stacks: []Stack{{Name: "app", Dir: d, Files: []string{"compose.yaml"}}}, files: map[string]string{
		d + "/compose.yaml": `services:
  web:
    image: nginx
    env_file: ../shared/common.env
    volumes:
      - ../shared/proxy.conf:/etc/proxy.conf:ro
      - ../shared/www:/www:ro
      - ../data:/data
  api:
    image: nginx
    env_file:
      - path: ../shared/api.env
        required: true
      - ./local.env
secrets:
  db:
    file: ../shared/db_pass.txt
configs:
  site:
    file: ../shared/site.conf
  inline:
    content: x
`,
		d + "/local.env":         "WORKERS=2\n",
		sh + "/common.env":       "TZ=UTC\n",
		sh + "/api.env":          "API_TOKEN=t0ken-from-shared\n",
		sh + "/proxy.conf":       "upstream {}\n",
		sh + "/www/index.html":   "<h1>hi</h1>\n",
		sh + "/db_pass.txt":      "pa55\n",
		sh + "/site.conf":        "site\n",
		"/srv/stacks/data/a.bin": "data",
	}}
	repo := t.TempDir()
	report, err := run(t, h, opts{Repo: repo, HostName: "box", Recipients: recipient(t)})
	if err != nil {
		t.Fatalf("%v\n%s", err, report)
	}
	app := filepath.Join(repo, "apps", "app")
	for f, plain := range map[string]string{"shared/common.env": "TZ=UTC\n", "shared/proxy.conf": "upstream {}\n", "shared/www/index.html": "<h1>hi</h1>\n",
		"shared/site.conf": "site\n", "local.env": "WORKERS=2\n", "shared/api.sops.env": "", "shared/db_pass.sops.txt": ""} {
		b, err := os.ReadFile(filepath.Join(app, f))
		switch {
		case err != nil:
			t.Errorf("%s: %v\n%s", f, err, report)
		case plain != "" && string(b) != plain:
			t.Errorf("%s = %q", f, b)
		case plain == "" && (!bytes.Contains(b, []byte("sops")) || bytes.Contains(b, []byte("t0ken-from-shared")) || bytes.Contains(b, []byte("pa55"))):
			t.Errorf("%s isn't encrypted: %s", f, b)
		}
	}
	compose, _ := os.ReadFile(filepath.Join(app, "compose.yaml"))
	for _, want := range []string{"env_file: ./shared/common.env", "./shared/proxy.conf:/etc/proxy.conf:ro", "./shared/www:/www:ro",
		"/srv/stacks/data:/data", "path: ./shared/api.env", "- ./local.env", "file: ./shared/db_pass.txt", "file: ./shared/site.conf"} {
		if !strings.Contains(string(compose), want) {
			t.Errorf("compose.yaml lacks %q:\n%s", want, compose)
		}
	}
	if !strings.Contains(report, "data     ../data → /srv/stacks/data") {
		t.Errorf("report:\n%s", report)
	}
}

// Data inside an engine's storage would go with that tool's data after the takeover: the stack fails, naming it
// (Q325); doco-cd's checkout in its volume is issue #9's case.
func TestImportRefusesDataInEngineStorage(t *testing.T) {
	for name, tc := range map[string]struct {
		dir     string
		volumes map[string]string
		want    string
	}{
		"a volume":       {"/var/lib/docker/volumes/doco-cd_data/_data/acme/app", map[string]string{"/var/lib/docker/volumes/doco-cd_data/_data": "doco-cd_data"}, "inside the volume doco-cd_data"},
		"rootless":       {"/home/u/.local/share/docker/volumes/v/_data/app", map[string]string{"/home/u/.local/share/docker/volumes/v/_data": "v"}, "inside the volume v"},
		"a volume gone":  {"/var/lib/docker/volumes/old/_data/app", nil, "inside the engine's storage /var/lib/docker/volumes"},
		"podman storage": {"/var/lib/containers/storage/volumes/x/_data/app", nil, "inside the engine's storage /var/lib/containers/storage"},
	} {
		t.Run(name, func(t *testing.T) {
			h := &fakeHost{volumes: tc.volumes, stacks: []Stack{{Name: "app", Dir: tc.dir, Files: []string{"compose.yaml"}}}, files: map[string]string{
				tc.dir + "/compose.yaml": "services:\n  web:\n    image: x\n    volumes: [./data:/data]\n",
				tc.dir + "/data/x":       "data",
			}}
			repo := t.TempDir()
			report, err := run(t, h, opts{Repo: repo, HostName: "box"})
			if err == nil || !strings.Contains(report, "✗ app: data is "+tc.dir+"/data, "+tc.want) || !strings.Contains(report, "move the data out of it") {
				t.Fatalf("%v\n%s", err, report)
			}
		})
	}
	if inStorage("/srv/app/data", map[string]string{"/var/lib/docker/volumes/v/_data": "v"}) != "" {
		t.Error("a path outside every storage counted as in one")
	}
}

// A copy from beside the stack landing on a file of the stack fails the stack, naming both (Q323).
func TestImportBesideCollides(t *testing.T) {
	d := "/srv/app"
	h := &fakeHost{stacks: []Stack{{Name: "app", Dir: d, Files: []string{"compose.yaml"}}}, files: map[string]string{
		d + "/compose.yaml": "services:\n  web:\n    image: x\n    env_file: [conf/a.env, ../conf/a.env]\n",
		d + "/conf/a.env":   "A=1\n",
		"/srv/conf/a.env":   "A=2\n",
		"/srv/compose.yaml": "services: {}\n",
	}}
	report, err := run(t, h, opts{HostName: "box"})
	if err == nil || !strings.Contains(report, "../conf/a.env and conf/a.env would both be conf/a.env in the Application") &&
		!strings.Contains(report, "conf/a.env and ../conf/a.env would both be conf/a.env in the Application") {
		t.Fatalf("%v\n%s", err, report)
	}
	// the stack's compose file and a copy of the one beside it
	h.files[d+"/compose.yaml"] = "services:\n  web:\n    image: x\n    volumes: [../compose.yaml:/c.yaml:ro]\n"
	if report, err := run(t, h, opts{HostName: "box"}); err == nil || !strings.Contains(report, "would both be compose.yaml") {
		t.Fatalf("%v\n%s", err, report)
	}
	// and .env, made of the stack's own and of secrets moved out of the compose file
	h.files[d+"/compose.yaml"] = "services:\n  web:\n    image: x\n    env_file: ../.env\n"
	h.files["/srv/.env"] = "A=1\n"
	h.files[d+"/.env"] = "B=1\n"
	if report, err := run(t, h, opts{HostName: "box"}); err == nil || !strings.Contains(report, "would both be .env") {
		t.Fatalf("%v\n%s", err, report)
	}
}

// One stack's files are one frame on the Agent's connection: more than MaxStack fails the stack (Q319).
func TestImportTooBig(t *testing.T) {
	d := "/srv/app"
	h := &fakeHost{stacks: []Stack{{Name: "app", Dir: d, Files: []string{"compose.yaml"}}}, files: map[string]string{
		d + "/compose.yaml": "services:\n  web:\n    image: x\nconfigs:\n  big:\n    file: ./big.json\n",
		d + "/big.json":     strings.Repeat("x", MaxStack+1),
	}}
	if report, err := run(t, h, opts{HostName: "box"}); err == nil || !strings.Contains(report, "its files come to 6.0 MB, more than the 6 MB") {
		t.Fatalf("%v\n%s", err, report)
	}
}

// Secrets with no key sent to encrypt them for fail the stack: never written in plain text.
func TestImportNoRecipients(t *testing.T) {
	if report, err := run(t, shopHost(), opts{HostName: "box"}); err == nil || !strings.Contains(report, "no key to encrypt them for") {
		t.Fatalf("%v\n%s", err, report)
	}
}

// The Agent's answer is input like any other: a file outside the Application's folder is refused.
func TestWriteRefusesPathsOutside(t *testing.T) {
	repo := t.TempDir()
	var out bytes.Buffer
	err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out},
		[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n"), "../../evil": []byte("x")}, Definition: definition("x", "apps/x")}})
	if err == nil || !strings.Contains(out.String(), `the Agent sent "../../evil", outside apps/x`) {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// definition is an imported Application's definition, as the Agent sends it.
func definition(name, path string) []byte {
	b, _ := appdef.MarshalAdopting(domain.Application{Name: name, Path: path, RepoURL: "https://example.com/r.git"})
	return b
}

// Nor a stack named so its folder lands outside the apps dir, or a definition for another Application or folder:
// nothing is written or removed, even with --force.
func TestWriteRefusesNames(t *testing.T) {
	def := definition
	for name, tc := range map[string]struct {
		r    Result
		want string
	}{
		"a name that climbs":      {Result{Name: "../../victim", Definition: def("x", "apps/x")}, `"../../victim" is not a valid Application name`},
		"another's definition":    {Result{Name: "blog", Definition: def("shop", "apps/blog")}, `the definition sent for blog isn't blog's in apps/blog`},
		"another folder":          {Result{Name: "blog", Definition: def("blog", "elsewhere")}, `the definition sent for blog isn't blog's in apps/blog`},
		"a definition unreadable": {Result{Name: "blog", Definition: []byte("{")}, `the definition sent for blog isn't blog's in apps/blog`},
	} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			repo := filepath.Join(parent, "repo")
			victim := filepath.Join(parent, "victim")
			os.MkdirAll(filepath.Join(victim, "keep"), 0o755)
			var out bytes.Buffer
			tc.r.Files = map[string][]byte{"compose.yaml": []byte("services: {}\n")}
			err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out, Force: true}, []Result{tc.r})
			if err == nil || !strings.Contains(out.String(), tc.want) {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if _, err := os.Stat(filepath.Join(victim, "keep")); err != nil {
				t.Fatal("a folder outside the repository removed")
			}
			if _, err := os.Stat(repo); err == nil {
				t.Fatal("something written")
			}
		})
	}
}

// Q572: the CLI makes each definition from what it asked: the answer's own host, repoURL, revision and Auto-Sync
// settings are not used; and a stack it didn't ask for, one already defined, or one answered twice is refused, its
// folder left as it was even with --force.
func TestWriteMakesDefinitionFromRequest(t *testing.T) {
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "apps", "billing"), 0o755)
	os.WriteFile(filepath.Join(repo, "apps", "billing", "compose.yaml"), []byte("services: {billing: {image: billing:1}}\n"), 0o644)
	other, _ := appdef.Marshal(domain.Application{Name: "grafana", Path: "apps/grafana", RepoURL: "https://example.org/other.git",
		TargetRevision: "dev", Host: "db", ComposeFiles: []string{"./main.yaml"}, AutoSync: true, SelfHeal: true, Prune: true})
	files := func(name string) map[string][]byte {
		return map[string][]byte{name: []byte("services:\n  app:\n    image: other\n")}
	}
	req := Request{RepoURL: "https://example.com/r.git", Revision: "main", HostName: "web", Only: []string{"blog", "grafana"},
		Defined: []string{"blog"}}
	var out bytes.Buffer
	err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Force: true, Out: &out, Request: req}, []Result{
		{Name: "grafana", Definition: other, Files: files("main.yaml")},
		{Name: "billing", Definition: definition("billing", "apps/billing"), Files: files("compose.yaml")},
		{Name: "blog", Definition: definition("blog", "apps/blog"), Files: files("compose.yaml")},
		{Name: "grafana", Definition: definition("grafana", "apps/grafana"), Files: files("compose.yaml")},
	})
	if err == nil || err.Error() != "not imported: billing, blog, grafana" {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, want := range []string{
		"✗ billing: the answer has stack billing, not among the stacks asked for (blog, grafana): nothing of it written; your OmegaCD may be compromised",
		"✗ blog: the answer has stack blog, already defined in the checkout, so not asked for: nothing of it written",
		"✗ grafana: the answer has stack grafana, in the answer twice: nothing of it written",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("not said: %s\n%s", want, out.String())
		}
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "apps", "billing", "compose.yaml")); !strings.Contains(string(b), "billing:1") {
		t.Errorf("apps/billing changed: %s", b)
	}
	b, _ := os.ReadFile(filepath.Join(repo, "platform", "apps.yaml"))
	apps, err := appdef.Decode("apps.yaml", b)
	if err != nil || len(apps) != 1 {
		t.Fatalf("%v: %s", err, b)
	}
	want := domain.Application{Name: "grafana", Path: "apps/grafana", RepoURL: req.RepoURL, TargetRevision: "main", Host: "web",
		ComposeFiles: []string{"main.yaml"}, Adopt: true, Kind: domain.KindCompose}
	if a := apps[0]; !reflect.DeepEqual(a, want) {
		t.Errorf("definition %+v, want %+v:\n%s", a, want, b)
	}
}

// The helper container reaches paths beside the stack by mounting the folder above it that holds them all.
func TestWithin(t *testing.T) {
	base, rel := within("/a/b", []string{"x", "../c/y", ".."})
	if base != "/a" || !slices.Equal(rel, []string{"b/x", "c/y", "."}) {
		t.Fatalf("within: %s %v", base, rel)
	}
	for p, want := range map[string]string{"b/x": "x", "c/y": "../c/y", ".": ".."} {
		if got := back(base, "/a/b", p); got != want {
			t.Errorf("back(%q) = %q, want %q", p, got, want)
		}
	}
	if base, rel := within("/a", []string{"../../x"}); base != "/" || !slices.Equal(rel, []string{"x"}) {
		t.Errorf("up to the root: %s %v", base, rel)
	}
	for in, want := range map[string]string{"a/b": "a/b", "../a": "a", "../../a/b": "a/b", "..": ".", "../..": "."} {
		if got := local(in); got != want {
			t.Errorf("local(%q) = %q, want %q", in, got, want)
		}
	}
}

// The definitions file can't be written (a folder in its place): the stack is reported as not imported.
func TestWriteDefinitionsUnwritable(t *testing.T) {
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "platform", "apps.yaml"), 0o755)
	var out bytes.Buffer
	err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out},
		[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n")}, Definition: definition("x", "apps/x")}})
	if err == nil || !strings.Contains(out.String(), "✗ x: read ") {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// A stack whose folder the Agent didn't say (an older Agent's answer) is written without the "ran from" note (Q440).
func TestWriteWithoutFrom(t *testing.T) {
	repo := t.TempDir()
	var out bytes.Buffer
	err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out},
		[]Result{{Name: "x", Report: Report{AppDir: "apps/x"}, Files: map[string][]byte{"compose.yaml": []byte("services: {}\n")}, Definition: definition("x", "apps/x")}})
	if err != nil || strings.Contains(out.String(), "after the takeover") {
		t.Fatalf("%v\n%s", err, out.String())
	}
}

// Q569: the Control Plane relays the keys to the Agent, so a secret that comes back encrypted for other keys than the
// person accepted, or isn't SOPS, writes nothing of its stack; one for the keys is written with a new data key, made
// with the person's key (one the Control Plane passed on opens nothing then), or kept with --host-only.
func TestWriteRefusesOtherKeys(t *testing.T) {
	ids := make([]*age.X25519Identity, 3)
	keys := make([]string, 3)
	for i := range keys {
		ids[i], _ = age.GenerateX25519Identity()
		keys[i] = ids[i].Recipient().String()
	}
	theirs, err := secrets.Encrypt([]byte("A=1\n"), "app.sops.env", keys[2:])
	if err != nil {
		t.Fatal(err)
	}
	ours, _ := secrets.Encrypt([]byte("A=1\n"), "app.sops.env", []string{keys[1], keys[0]})
	hostFile, _ := secrets.Encrypt([]byte("A=1\n"), "app.sops.env", keys[:1]) // the Host's key alone
	for name, tc := range map[string]struct {
		file     []byte
		key      string // the person's, where sops reads it
		hostOnly bool   // and the Host's key alone, but where a person's is among the keys
		want     string
	}{
		"another key":                            {theirs, ids[0].String(), false, "app.sops.env came back encrypted for " + keys[2] + ", not the keys you accepted: nothing of x written"},
		"not sops":                               {[]byte("A=1\n"), ids[0].String(), false, "read the keys app.sops.env"},
		"no key of yours":                        {ours, ids[2].String(), false, "your key must be where sops reads it"},
		"no key, --host-only":                    {hostFile, ids[2].String(), true, "apps/x/app.sops.env keeps the data key the Agent made"},
		"--host-only, a person's key among them": {ours, ids[2].String(), true, "your key must be where sops reads it"},
		"the keys":                               {ours, ids[0].String(), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("SOPS_AGE_KEY", tc.key)
			t.Setenv("SOPS_AGE_KEY_FILE", "")
			repo := t.TempDir()
			var out bytes.Buffer
			rcpt := keys[:2]
			if bytes.Equal(tc.file, hostFile) {
				rcpt = keys[:1]
			}
			err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out, Recipients: rcpt, HostOnly: tc.hostOnly},
				[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n"), "app.sops.env": tc.file}, Definition: definition("x", "apps/x")}})
			written, statErr := os.ReadFile(filepath.Join(repo, "apps/x/app.sops.env"))
			switch {
			case tc.hostOnly && len(rcpt) == 1:
				if err != nil || !bytes.Equal(written, hostFile) || !strings.Contains(out.String(), tc.want) {
					t.Fatalf("%v\n%s", err, out.String())
				}
				// kept only as the Agent makes them: one encrypting less refused; settings their secret keys only kept
				settings, _ := secrets.EncryptKeys([]byte("webhookSecret: x\npollInterval: 1m\n"), "omegacd.sops.yaml", keys[:1], config.SecretKeys)
				out.Reset()
				if err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out, Recipients: keys[:1], HostOnly: true, Force: true},
					[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n"), "omegacd.sops.yaml": settings}, Definition: definition("x", "apps/x")}}); err != nil {
					t.Fatalf("%v\n%s", err, out.String())
				}
				little, _ := secrets.EncryptKeys([]byte("DB_PASSWORD=hunter2-topsecret\n"), "app.sops.env", keys[:1], "^NOMATCH$")
				out.Reset()
				err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out, Recipients: keys[:1], HostOnly: true, Force: true},
					[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n"), "app.sops.env": little}, Definition: definition("x", "apps/x")}})
				if b, _ := os.ReadFile(filepath.Join(repo, "apps/x/app.sops.env")); err == nil || bytes.Contains(b, []byte("hunter2")) ||
					!strings.Contains(out.String(), "app.sops.env doesn't encrypt what the Agent does") {
					t.Fatalf("%v\n%s", err, out.String())
				}
			case tc.want == "":
				dir := t.TempDir()
				os.WriteFile(filepath.Join(dir, "app.sops.env"), written, 0o600)
				_, decErr := (secrets.Decryptor{}).DecryptDir(dir, []string{ids[1].String()})
				if err != nil || statErr != nil || decErr != nil || bytes.Equal(written, ours) {
					t.Fatalf("%v %v %v\n%s", err, statErr, decErr, out.String())
				}
				if dk(t, written, ids[1]) == dk(t, ours, ids[1]) {
					t.Fatal("written with the data key the Agent made")
				}
				// what is encrypted is the Agent's choice, not the relayed file's: all of it
				chosen, _ := secrets.EncryptKeys([]byte("DB_PASSWORD=hunter2-topsecret\n"), "app.sops.env", keys[:2], "^NOMATCH$")
				if err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out, Recipients: keys[:2], Force: true},
					[]Result{{Name: "x", Files: map[string][]byte{"compose.yaml": []byte("services: {}\n"), "app.sops.env": chosen}, Definition: definition("x", "apps/x")}}); err != nil {
					t.Fatal(err)
				}
				if b, _ := os.ReadFile(filepath.Join(repo, "apps/x/app.sops.env")); bytes.Contains(b, []byte("hunter2")) || bytes.Contains(b, []byte("encrypted_regex")) {
					t.Fatalf("a value left plain as the relayed file chose:\n%s", b)
				}
			default:
				if err == nil || !strings.Contains(out.String(), tc.want) || statErr == nil {
					t.Fatalf("%v %v\n%s", err, statErr, out.String())
				}
			}
		})
	}
}

// dk is the data key of a SOPS dotenv file, opened with id.
func dk(t *testing.T, file []byte, id *age.X25519Identity) string {
	t.Helper()
	t.Setenv("SOPS_AGE_KEY", id.String())
	tree, err := (&sopsdotenv.Store{}).LoadEncryptedFile(file)
	if err != nil {
		t.Fatal(err)
	}
	key, err := tree.Metadata.GetDataKeyWithKeyServices([]keyservice.KeyServiceClient{keyservice.NewLocalClient()}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return string(key)
}

// Q569: what the Agent encrypts never comes back in plain text but through a Control Plane relaying it: a secret's
// file under a plain name, one in a compose file's environment, a Compose secret's file; nothing of the stack written.
func TestWriteRefusesPlainSecrets(t *testing.T) {
	compose := func(s string) map[string][]byte { return map[string][]byte{"compose.yaml": []byte(s)} }
	with := func(m map[string][]byte, rel, s string) map[string][]byte { m[rel] = []byte(s); return m }
	for name, tc := range map[string]struct {
		files map[string][]byte
		want  string
	}{
		"an env file":       {with(compose("services: {web: {image: x, env_file: [db.env]}}\n"), "db.env", "DB_PASSWORD=hunter2-topsecret\n"), "db.env came back in plain text"},
		"a key by its name": {with(compose("services: {web: {image: x}}\n"), "tls/server.key", "k\n"), "tls/server.key came back in plain text"},
		"environment, a map": {compose("services:\n  web:\n    image: x\n    environment: {DB_PASSWORD: hunter2-topsecret}\n"),
			"compose.yaml: service web sets DB_PASSWORD in plain text"},
		"environment, a list": {compose("services:\n  web:\n    image: x\n    environment: [API_TOKEN=hunter2-topsecret, MODE=prod]\n"),
			"compose.yaml: service web sets API_TOKEN in plain text"},
		"a Compose secret's file": {with(compose("services: {web: {image: x, secrets: [pw]}}\nsecrets:\n  pw: {file: ./pw.txt}\n"), "pw.txt", "hunter2\n"),
			"compose.yaml: secret pw's file came back in plain text"},
		"a compose file not YAML": {compose("services: [\n"), "compose.yaml: yaml"},
		"export in .env":          {with(compose("services: {web: {image: x}}\n"), ".env", "export DB_PASSWORD=hunter2-topsecret\n"), ".env came back in plain text"},
		"single-quoted, a $ kept": {with(compose("services: {web: {image: x, env_file: [app.env]}}\n"), "app.env", "DB_PASSWORD='hunter2$'\n"), "app.env came back in plain text"},
		"an included file": {with(compose("include: [inc.yaml]\n"), "inc.yaml", "services: {web: {image: x, environment: {DB_PASSWORD: hunter2-topsecret}}}\n"),
			"inc.yaml: service web sets DB_PASSWORD in plain text"},
		"a compose file not sent": {compose("services: {web: {image: x}}\n"), "its definition names other.yaml, which isn't among the files"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			var out bytes.Buffer
			def := definition("x", "apps/x")
			if name == "a compose file not sent" { // ./compose.yaml is compose.yaml: checked; other.yaml isn't there
				def, _ = appdef.MarshalAdopting(domain.Application{Name: "x", Path: "apps/x", RepoURL: "https://example.com/r.git", ComposeFiles: []string{"./compose.yaml", "other.yaml"}})
			}
			err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out},
				[]Result{{Name: "x", Files: tc.files, Definition: def}})
			if _, statErr := os.Stat(filepath.Join(repo, "apps/x")); err == nil || statErr == nil ||
				!strings.Contains(out.String(), tc.want) || !strings.Contains(out.String(), "nothing of x written") {
				t.Fatalf("%v\n%s", err, out.String())
			}
		})
	}
	// what the Agent leaves plain passes: references, a plain setting, a secret encrypted
	repo := t.TempDir()
	var out bytes.Buffer
	files := with(compose("services:\n  web:\n    image: x\n    environment:\n      - DB_PASSWORD=${DB_PASSWORD}\n      - MODE=prod\n    secrets: [pw]\nsecrets:\n  pw: {file: ./pw.txt}\n"),
		"site.conf", "server {}\n")
	files["list.yaml"] = []byte("- a\n- b\n") // YAML, not a compose file: none of its concern
	if err := Write(Options{Repo: repo, AppsDir: "apps", Definitions: "platform/apps.yaml", Out: &out},
		[]Result{{Name: "x", Files: files, Definition: definition("x", "apps/x")}}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
}
