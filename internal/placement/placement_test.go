package placement

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

func TestMain(m *testing.M) { os.Exit(gokit.Main(m)) }

const balanced = `backend = "rex"

[placement]
policy = "balanced"

[placement.machines.local]
weight = 1
arch = "arm64"

[placement.machines.box2]
weight = 2
arch = "amd64"

[placement.machines.Alpha]
weight = 0.5
`

func TestNoTableIsPolicyOffAndOtherTopLevelKeysAreNotItsBusiness(t *testing.T) {
	for _, text := range []string{"", `backend = "herdr"`, "backend = \"rex\"\n[other]\nx = 1\n"} {
		config, err := Parse(text)
		if err != nil || config.Policy != PolicyOff || config.Enabled() || len(config.Machines) != 0 ||
			config.Brake != (Brake{15, 1.5}) {
			t.Errorf("%q: %+v %v", text, config, err)
		}
	}
	config, err := Load(filepath.Join(t.TempDir(), "missing.toml"))
	if err != nil || config.Enabled() {
		t.Fatal(config, err)
	}
}

func TestABalancedTableKeepsItsMachinesInConfigurationOrder(t *testing.T) {
	config, err := Parse(balanced)
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled() || len(config.Machines) != 3 {
		t.Fatalf("%+v", config)
	}
	want := []Machine{{"local", 1, "arm64"}, {"box2", 2, "amd64"}, {"Alpha", 0.5, ""}}
	for index, machine := range want {
		if config.Machines[index] != machine {
			t.Errorf("machine %d: %+v, want %+v", index, config.Machines[index], machine)
		}
	}
	if config.Machine("BOX2") == nil || config.Machine("alpha").Label != "Alpha" || config.Machine("box3") != nil {
		t.Error("labels match without regard to case")
	}
	braked, err := Parse(balanced + "[placement.brake]\nmin_mem_available_pct = 20\nmax_load_per_core = 2\n")
	if err != nil || braked.Brake != (Brake{20, 2}) {
		t.Fatal(braked, err)
	}
}

func TestEveryInvalidValueIsRefusedNamingItsKey(t *testing.T) {
	local := "[placement.machines.local]\nweight = 1\n"
	for _, tc := range []struct {
		name, text, key, reason string
	}{
		{"not TOML", "[placement\n", "config", "not valid TOML"},
		{"not a table", "placement = 1\n", "placement", "must be a table"},
		{"unknown key", "[placement]\npolicy = \"off\"\nspread = 1\n", "placement.spread", "unknown key"},
		{"no policy", "[placement]\n" + strings.ReplaceAll(local, "[placement.", "[placement."), "placement.policy", "missing"},
		{"unknown policy", "[placement]\npolicy = \"overflow\"\n", "placement.policy", `"overflow" is not one of off, balanced`},
		{"policy not a string", "[placement]\npolicy = true\n", "placement.policy", "true is not one of"},
		{"zero weight", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 0\n",
			"placement.machines.local.weight", "0 is not a positive number"},
		{"negative weight", "[placement]\npolicy = \"balanced\"\n" + local + "[placement.machines.box2]\nweight = -2\n",
			"placement.machines.box2.weight", "-2 is not a positive number"},
		{"weight a string", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = \"1\"\n",
			"placement.machines.local.weight", `"1" is not a number`},
		{"weight a bool", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = true\n",
			"placement.machines.local.weight", "true is not a number"},
		{"weight nan", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = nan\n",
			"placement.machines.local.weight", "not a positive number"},
		{"weight inf", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = inf\n",
			"placement.machines.local.weight", "not a positive number"},
		{"no weight", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\narch = \"arm64\"\n",
			"placement.machines.local.weight", "missing"},
		{"unknown arch", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\narch = \"x86_64\"\n",
			"placement.machines.local.arch", `"x86_64" is not one of amd64, arm64`},
		{"unknown machine key", "[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\ncores = 4\n",
			"placement.machines.local.cores", "unknown key"},
		{"machine not a table", "[placement]\npolicy = \"balanced\"\n[placement.machines]\nlocal = 1\n",
			"placement.machines.local", "must be a table"},
		{"reserved name misspelled", "[placement]\npolicy = \"balanced\"\n" + local + "[placement.machines.Local]\nweight = 1\n",
			"placement.machines.Local", `spelled "local"`},
		{"same label twice", "[placement]\npolicy = \"balanced\"\n" + local + "[placement.machines.box2]\nweight = 1\n" +
			"[placement.machines.BOX2]\nweight = 1\n", "placement.machines.BOX2", "the same machine as box2"},
		{"balanced without local", "[placement]\npolicy = \"balanced\"\n[placement.machines.box2]\nweight = 1\n",
			"placement.machines.local", "missing"},
		{"unknown brake key", "[placement]\npolicy = \"off\"\n[placement.brake]\nswap = 1\n", "placement.brake.swap", "unknown key"},
		{"unknown brake key with no number", "[placement]\npolicy = \"off\"\n[placement.brake]\nenabled = false\n",
			"placement.brake.enabled", "unknown key"},
		{"brake not positive", "[placement]\npolicy = \"off\"\n[placement.brake]\nmax_load_per_core = 0\n",
			"placement.brake.max_load_per_core", "not a positive number"},
		{"brake above 100 %", "[placement]\npolicy = \"off\"\n[placement.brake]\nmin_mem_available_pct = 100\n",
			"placement.brake.min_mem_available_pct", "not a percentage below 100"},
		{"brake not a table", "[placement]\npolicy = \"off\"\nbrake = 2\n", "placement.brake", "must be a table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config, err := Parse(tc.text)
			var refusal *Error
			if !errors.As(err, &refusal) || config != nil {
				t.Fatalf("not refused: %+v %v", config, err)
			}
			if refusal.Key != tc.key || !strings.Contains(refusal.Reason, tc.reason) {
				t.Errorf("%s: %s, want %s: …%s…", tc.name, err, tc.key, tc.reason)
			}
		})
	}
}

func TestAnOffPolicyStillValidatesItsMachines(t *testing.T) {
	config, err := Parse("[placement]\npolicy = \"off\"\n[placement.machines.box2]\nweight = 2\n")
	if err != nil || config.Enabled() || len(config.Machines) != 1 {
		t.Fatal(config, err)
	}
	if _, err := Parse("[placement]\npolicy = \"off\"\n[placement.machines.box2]\nweight = 0\n"); err == nil {
		t.Fatal("an off policy's invalid machine is accepted")
	}
}

func TestLoadNamesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	os.WriteFile(path, []byte("[placement]\npolicy = \"spread\"\n"), 0o644)
	_, err := Load(path)
	if err == nil || !strings.HasPrefix(err.Error(), path+": placement.policy: ") {
		t.Fatal(err)
	}
}

func TestASavedMachineLabeledLocalConflictsWithTheReservedName(t *testing.T) {
	if err := SavedConflict([]string{"box2", "mac"}); err != nil {
		t.Fatal(err)
	}
	if err := SavedConflict([]string{"box2", "Local"}); err == nil || !strings.Contains(err.Error(), `labeled "Local"`) {
		t.Fatal(err)
	}
}
