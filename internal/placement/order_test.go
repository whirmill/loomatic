package placement

import (
	"slices"
	"strings"
	"testing"
)

func labels(order []Machine) []string {
	var found []string
	for _, machine := range order {
		found = append(found, machine.Label)
	}
	return found
}

// place starts n lanes one after the other, each on the first machine of the order: the lanes per machine.
func place(config *Config, n int) map[string]int {
	open := map[string]int{}
	for range n {
		open[config.Order(open, "", nil)[0].Label]++
	}
	return open
}

func TestWeightsOneToTwoSplitTwoPlusThreeAtFiveAndFivePlusNineAtFourteenFirstLocal(t *testing.T) {
	config, err := Parse("[placement]\npolicy = \"balanced\"\n[placement.machines.local]\nweight = 1\n" +
		"[placement.machines.box2]\nweight = 2\n")
	if err != nil {
		t.Fatal(err)
	}
	if first := config.Order(map[string]int{}, "", nil)[0].Label; first != Local {
		t.Fatal("the first lane is local", first)
	}
	if got := place(config, 5); got[Local] != 2 || got["box2"] != 3 {
		t.Fatal("five lanes", got)
	}
	if got := place(config, 14); got[Local] != 5 || got["box2"] != 9 {
		t.Fatal("fourteen lanes", got)
	}
}

func TestATieGoesToThisMachineThenToConfigurationOrder(t *testing.T) {
	config, err := Parse("[placement]\npolicy = \"balanced\"\n[placement.machines.zeta]\nweight = 1\n" +
		"[placement.machines.alpha]\nweight = 1\n[placement.machines.local]\nweight = 1\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := labels(config.Order(nil, "", nil)); !slices.Equal(got, []string{"local", "zeta", "alpha"}) {
		t.Fatal(got)
	}
	if got := labels(config.Order(map[string]int{"local": 1}, "", nil)); !slices.Equal(got, []string{"zeta", "alpha", "local"}) {
		t.Fatal("a busier machine goes last", got)
	}
}

func TestArchKeepsOnlyThatArchitectureAndAnUnknownOneForItsProbe(t *testing.T) {
	config, err := Parse(balanced)
	if err != nil {
		t.Fatal(err)
	}
	if got := labels(config.Order(nil, "amd64", nil)); !slices.Equal(got, []string{"box2", "Alpha"}) {
		t.Fatal("Alpha gives no arch: its probe decides", got)
	}
	if got := labels(config.Order(nil, "amd64", func(string) string { return "arm64" })); !slices.Equal(got, []string{"box2"}) {
		t.Fatal(got)
	}
	if got := labels(config.Order(nil, "arm64", nil)); !slices.Equal(got, []string{"local", "Alpha"}) {
		t.Fatal(got)
	}
}

func TestNormalizeArch(t *testing.T) {
	for text, want := range map[string]string{"x86_64": "amd64", "AMD64": "amd64", "aarch64": "arm64", "arm64": "arm64"} {
		if got, ok := NormalizeArch(text); !ok || got != want {
			t.Error(text, got)
		}
	}
	for _, text := range []string{"", "i386", "riscv64", "armv7l"} {
		if _, ok := NormalizeArch(text); ok {
			t.Error(text)
		}
	}
}

func TestTheBrakeSkipsMemoryPressureLowMemoryAndLoadPerCore(t *testing.T) {
	brake := Off().Brake
	level := func(n int) *int { return &n }
	pct := func(n float64) *float64 { return &n }
	cases := []struct {
		health Health
		want   string
	}{
		{Health{OS: "darwin", Cores: 10, Load1: 5, MemoryPressure: level(1)}, ""},
		{Health{OS: "darwin", Cores: 10, Load1: 5, MemoryPressure: level(2)}, "memory pressure warning"},
		{Health{OS: "darwin", Cores: 10, Load1: 5, MemoryPressure: level(4)}, "memory pressure critical"},
		{Health{OS: "linux", Cores: 16, Load1: 4, MemAvailablePct: pct(15)}, ""},
		{Health{OS: "linux", Cores: 16, Load1: 4, MemAvailablePct: pct(9.6)}, "memory available 10% < 15%"},
		{Health{OS: "linux", Cores: 16, Load1: 24, MemAvailablePct: pct(50)}, ""},
		{Health{OS: "linux", Cores: 16, Load1: 24.5, MemAvailablePct: pct(50)}, "load 1.53 per core > 1.5"},
		{Health{OS: "linux"}, ""}, // nothing known: never distress
	}
	for _, item := range cases {
		if got := brake.Distress(item.health); got != item.want {
			t.Errorf("%+v: %q, want %q", item.health, got, item.want)
		}
	}
	custom := Brake{MinMemAvailablePct: 30, MaxLoadPerCore: 0.5}
	if got := custom.Distress(Health{Cores: 4, Load1: 3, MemAvailablePct: pct(20)}); !strings.Contains(got, "< 30%") ||
		!strings.Contains(got, "> 0.5") {
		t.Fatal(got)
	}
}
