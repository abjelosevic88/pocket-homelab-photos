package immichpin

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPinIsExactAndConsistent(t *testing.T) {
	p := Current
	v := MustParse(p.Version)
	if v.Pre != "" {
		t.Fatalf("the pin is a prerelease: %s", p.Version)
	}
	digest := regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
	for name, img := range map[string]string{"server": p.Server, "machine_learning": p.MachineLearning, "machine_learning_openvino": p.MachineLearningOpenVINO, "database": p.Database, "redis": p.Redis} {
		if !digest.MatchString(img) {
			t.Errorf("%s isn't pinned by digest: %s", name, img)
		}
	}
	if Tag(p.Server) != "v"+p.Version || Tag(p.MachineLearning) != "v"+p.Version {
		t.Errorf("server/ML tags %s, %s don't match version %s", Tag(p.Server), Tag(p.MachineLearning), p.Version)
	}
	lo, hi := MustParse(p.TestedExternal.Min), MustParse(p.TestedExternal.Max)
	if lo.Compare(hi) > 0 || v.Compare(lo) < 0 || v.Compare(hi) > 0 {
		t.Errorf("tested range %s–%s must hold the pin %s", lo, hi, v)
	}
}

// The shipped compose file runs exactly the pinned images, and no floating tag is left.
func TestComposeUsesThePin(t *testing.T) {
	raw, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	compose := string(raw)
	for _, img := range []string{Current.Server, Current.MachineLearning, Current.Database, Current.Redis} {
		if !strings.Contains(compose, img) {
			t.Errorf("docker-compose.yml doesn't use %s", img)
		}
	}
	for _, floating := range []string{":release", ":v3}", ":v3-", "IMMICH_VERSION:-"} {
		if strings.Contains(compose, floating) {
			t.Errorf("docker-compose.yml still has a floating Immich tag (%s)", floating)
		}
	}
	if !strings.Contains(compose, "immich-pin-guard:\n        condition: service_completed_successfully") {
		t.Error("immich-server doesn't wait for immich-pin-guard")
	}
}

func TestVersions(t *testing.T) {
	order := []string{"2.9.9", "3.4.1", "3.4.2-rc.1", "v3.4.2", "3.4.10", "3.5.0", "4.0.0-rc.0", "4.0.0"}
	for i := 1; i < len(order); i++ {
		if MustParse(order[i-1]).Compare(MustParse(order[i])) >= 0 {
			t.Errorf("%s should be before %s", order[i-1], order[i])
		}
	}
	for _, bad := range []string{"", "v3", "release", "3.4", "3.4.x"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q parsed", bad)
		}
	}
}

func TestCheckPin(t *testing.T) {
	cases := []struct {
		pin, installed string
		ok             bool
	}{
		{"3.4.2", "", true},
		{"3.4.2", "3.4.2", true},
		{"3.5.0", "3.4.2", true},
		{"3.4.1", "3.4.2", false},
		{"2.9.0", "3.4.2", false},
		{"release", "3.4.2", false},
	}
	for _, c := range cases {
		if err := CheckPin(c.pin, c.installed); (err == nil) != c.ok {
			t.Errorf("pin %s on %s: %v", c.pin, c.installed, err)
		}
	}
}

// The guard in docker-compose.yml, run with a pretend psql: it refuses a lower pin.
func TestComposeGuardRefusesALowerPin(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	raw, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(raw), "  immich-pin-guard:\n")
	if !ok {
		t.Fatal("no immich-pin-guard")
	}
	_, rest, _ = strings.Cut(rest, "    command:\n      - |\n")
	script, _, _ := strings.Cut(rest, "\n    depends_on:")
	var lines []string
	for _, l := range strings.Split(script, "\n") {
		lines = append(lines, strings.TrimPrefix(l, "        "))
	}
	body := strings.ReplaceAll(strings.Join(lines, "\n"), "$$", "$") // compose's escaping
	dir := t.TempDir()
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write("guard.sh", body)
	write("pg_isready", "#!/bin/sh\nexit 0\n")
	// psql answers from FAKE_TABLE ("t"/"f"), FAKE_VERSIONS (lines) and FAKE_DOWN (fail)
	write("psql", "#!/bin/sh\n[ -n \"$FAKE_DOWN\" ] && exit 2\ncase \"$*\" in *to_regclass*) echo \"$FAKE_TABLE\";; *) printf '%b' \"$FAKE_VERSIONS\";; esac\n")
	cases := []struct {
		name, pin, table, versions, down string
		ok                               bool
	}{
		{"new library", "v3.4.2", "f", "", "", true},
		{"same version", "v3.4.2", "t", `v3.3.6\nv3.4.1\nv3.4.2\n`, "", true},
		{"upgrade", "v3.5.0", "t", `v3.4.2\n`, "", true},
		{"lower pin", "v3.4.1", "t", `v3.3.6\nv3.4.2\nv3.4.1\n`, "", false},
		{"patch 10 after 9", "v3.4.9", "t", `v3.4.10\n`, "", false},
		{"floating tag on a library", "release", "t", `v3.4.2\n`, "", false},
		{"floating major tag", "v3", "t", `v3.4.2\n`, "", false},
		{"next major's prerelease", "v4.0.0-rc.0", "t", `v3.4.2\n`, "", true},
		{"a prerelease after its release", "v4.0.0-rc.0", "t", `v3.4.2\nv4.0.0-rc.0\nv4.0.0\n`, "", false},
		{"the release after its prerelease", "v4.0.0", "t", `v3.4.2\nv4.0.0-rc.0\n`, "", true},
		{"a later prerelease", "v4.0.0-rc.1", "t", `v4.0.0-rc.0\n`, "", true},
		{"database unreadable", "v3.4.2", "t", "", "1", false},
	}
	for _, c := range cases {
		cmd := exec.Command("bash", filepath.Join(dir, "guard.sh"))
		cmd.Env = []string{
			"PATH=" + dir + ":" + os.Getenv("PATH"),
			"IMMICH_PIN=ghcr.io/immich-app/immich-server:" + c.pin + "@sha256:0000",
			"FAKE_TABLE=" + c.table, "FAKE_VERSIONS=" + c.versions, "FAKE_DOWN=" + c.down,
		}
		out, err := cmd.CombinedOutput()
		if (err == nil) != c.ok {
			t.Errorf("%s: exit %v, want ok=%v\n%s", c.name, err, c.ok, out)
		}
	}
}
