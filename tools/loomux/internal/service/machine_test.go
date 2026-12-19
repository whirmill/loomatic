package service

// test_mux_service_generic.py, --machine and the knobs.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tools/loomux/internal/pyjson"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

func host(backend, name, id string, enabled bool, target, unusable *string) shared.Host {
	return shared.Host{Backend: backend, Name: name, ID: &id, Enabled: enabled, SSHTarget: target, Unusable: unusable}
}

// test_machine_routes_through_the_providers_saved_machines
func TestMachineRoutesThroughTheProvidersSavedMachines(t *testing.T) {
	home(t)
	svc, fake, _ := service(t)
	fake.Hosts = []shared.Host{host("fake", "Box2", "h1", true, ptr("me@box"), nil),
		host("fake", "off", "h2", false, ptr("me@off"), nil),
		host("fake", "lan", "h3", true, nil, ptr("no ssh:// endpoint to drive it over SSH (endpoints: tcp://10.0.0.2:7000)"))}
	target, env, err := svc.machineRoute("box2")
	want(t, []any{target, env, err}, []any{"me@box", []string{"LOOMUX_SERVICE_MACHINE=Box2", "MUX_SERVICE_MACHINE=Box2"}, nil})
	target, _, _ = svc.machineRoute("h1")
	want(t, target, "me@box")
	_, _, err = svc.machineRoute("nowhere")
	refused(t, err, `no saved machine 'nowhere' \(fake hosts\)`)
	_, _, err = svc.machineRoute("off")
	refused(t, err, "the saved machine off is disabled")
	_, _, err = svc.machineRoute("lan")
	refused(t, err, `the saved machine lan has no usable ssh:// endpoint \(tcp://10\.0\.0\.2:7000\): loomux-service `+
		`--machine runs over SSH`)
	entry := testEntry
	entry.RemoteBackend = true
	remote := New(fake, entry)
	_, env, _ = remote.machineRoute("box2")
	// The former names during the compatibility release (#310): a machine of either release reads them.
	want(t, env, []string{"LOOMUX_BACKEND=fake", "MUX_BACKEND=fake", "LOOMUX_SERVICE_MACHINE=Box2",
		"MUX_SERVICE_MACHINE=Box2"})
}

const fakeSSH = "#!/bin/sh\nfor last; do :; done\necho \"ssh $*\" >> \"$FAKE_SSH_LOG\"\n" +
	"[ -n \"$FAKE_SSH_DOWN\" ] && { echo \"ssh: connect to host box: Connection refused\" >&2; exit 255; }\n" +
	"echo \"remote ran: $last\" > \"$FAKE_SSH_OUT\"\n"

// test_machine_runs_the_whole_command_there_over_ssh
func TestMachineRunsTheWholeCommandThereOverSSH(t *testing.T) {
	for _, remoteBackend := range []bool{true, false} {
		t.Run(map[bool]string{true: "loomux-service", false: "herdr-service"}[remoteBackend], func(t *testing.T) {
			root := home(t)
			os.Mkdir(filepath.Join(root, "bin"), 0o755)
			os.WriteFile(filepath.Join(root, "bin/ssh"), []byte(fakeSSH), 0o755)
			os.Setenv("PATH", filepath.Join(root, "bin")+":"+os.Getenv("PATH"))
			os.Setenv("FAKE_SSH_LOG", filepath.Join(root, "ssh.log"))
			sent := filepath.Join(root, "ssh.out")
			os.Setenv("FAKE_SSH_OUT", sent)
			entry := testEntry
			entry.RemoteBackend = remoteBackend
			svc, fake, out := serviceOf(t, entry)
			fake.Hosts = []shared.Host{host("fake", "Box2", "h1", true, ptr("me@box"), nil)}
			calls := len(fake.calls())
			env := "env LOOMUX_SERVICE_MACHINE=Box2 MUX_SERVICE_MACHINE=Box2"
			if remoteBackend {
				env = "env LOOMUX_BACKEND=fake MUX_BACKEND=fake LOOMUX_SERVICE_MACHINE=Box2 MUX_SERVICE_MACHINE=Box2"
			}
			remote := func(argv ...string) string {
				t.Helper()
				os.Remove(sent)
				if code := svc.Main(argv); code != 0 {
					_, stderr := out.take()
					t.Fatalf("%v: %d %s", argv, code, stderr)
				}
				text, _ := os.ReadFile(sent)
				return strings.TrimSpace(string(text))
			}
			want(t, remote("start", "web", "--machine", "box2", "--cwd", "~/src/app", "--ready", "Listening on", "--",
				"npm", "run", "dev"), fmt.Sprintf("remote ran: zsh -lc '%s mux-service start web --cwd "+
				`'"'"'~/src/app'"'"' --ready '"'"'Listening on'"'"' -- npm run dev'`, env))
			log, _ := os.ReadFile(filepath.Join(root, "ssh.log"))
			if !strings.HasPrefix(string(log), "ssh -o BatchMode=yes -o ConnectTimeout=10 -o ServerAliveInterval=15 "+
				"-o ServerAliveCountMax=4 -o ControlMaster=no -o ControlPath=none me@box ") {
				t.Fatal(string(log))
			}
			if len(fake.calls()) != calls || svc.Store.Read("web") != nil {
				t.Fatal("something ran here")
			}
			for _, test := range []struct {
				argv []string
				sent string
			}{
				{[]string{"list", "--machine", "box2"}, "list"},
				{[]string{"stop", "web", "api", "--machine", "box2"}, "stop web api"},
				{[]string{"restart", "web", "--m", "box2"}, "restart web"},
				{[]string{"start", "web", "--cwd", "/tmp", "--workspace", "w5", "--machine", "box2", "--", "echo", "hi"},
					"start web --cwd /tmp --workspace w5 -- echo hi"},
				{[]string{"start", "web", "--cwd", "/tmp", "--mac=box2", "--", "echo", "hi"},
					"start web --cwd /tmp -- echo hi"},
				{[]string{"start", "web", "--cwd", "/tmp", "--m", "box3", "--machine", "box2", "--", "echo", "hi"},
					"start web --cwd /tmp -- echo hi"},
			} {
				want(t, remote(test.argv...), fmt.Sprintf("remote ran: zsh -lc '%s mux-service %s'", env, test.sent))
			}
			os.Setenv("LOOMATIC_LANE", "lane-x")
			started := remote("start", "web", "--machine", "box2", "--cwd", "/srv", "--", "npm", "run", "dev")
			if !strings.HasSuffix(started, "mux-service start web --cwd /srv --lane-guard=lane-x -- npm run dev'") {
				t.Fatal(started)
			}
			restarted := remote("restart", "web", "--machine", "box2")
			if !strings.HasSuffix(restarted, "mux-service restart web --lane-guard=lane-x'") ||
				strings.Contains(started+restarted, "--lane-allow") {
				t.Fatal(restarted)
			}
			if listed := remote("list", "--machine", "box2"); !strings.HasSuffix(listed, "mux-service list'") {
				t.Fatal(listed)
			}
			os.Unsetenv("LOOMATIC_LANE")
			os.Setenv("LOOMATIC_LANE_SHIMS", "/old/shims")
			contains(t, remote("start", "web", "--machine", "box2", "--cwd", "/srv", "--", "npm", "run", "dev"),
				`'"'"'--lane-guard=(unnamed)'"'"' -- npm run dev'`)
			os.Unsetenv("LOOMATIC_LANE_SHIMS")
			os.Setenv("FAKE_SSH_DOWN", "1")
			want(t, svc.Main([]string{"stop", "web", "--machine", "box2"}), 255)
			os.Unsetenv("FAKE_SSH_DOWN")
			out.take()
			want(t, svc.Main([]string{"list", "--machine", "nowhere"}), 1)
			_, stderr := out.take()
			contains(t, stderr, "no saved machine 'nowhere'")
			want(t, svc.Main([]string{"stop", "../escape", "--machine", "box2"}), 2)
		})
	}
}

// test_on_the_machine_the_hints_name_it_and_a_forwarded_lane_is_kept
func TestOnTheMachineTheHintsNameItAndAForwardedLaneIsKept(t *testing.T) {
	root := home(t)
	os.Setenv("LOOMUX_SERVICE_MACHINE", "box2")
	svc, _, out := service(t)
	mustStart(t, svc, root, "web", nil, startOptions{})
	stdout, _ := out.take()
	contains(t, stdout, "stop with: loomux-service stop web --machine box2")
	_, err := start(svc, root, "web", nil, startOptions{})
	refused(t, err, "restart it: loomux-service restart web --machine box2")
	svc.List()
	stdout, _ = out.take()
	contains(t, stdout, "\tstop: loomux-service stop web --machine box2")
	if code := svc.Main([]string{"restart", "web", "--lane-guard=lane-x", "--lane-allow=merge"}); code != 0 {
		_, stderr := out.take()
		t.Fatal(stderr)
	}
	want(t, pyjson.Dump(svc.Store.Read("web").Value("lane")), `{"name": "lane-x"}`)
	want(t, svc.Stop([]string{"web"}), 0)
	out.take()
	svc.List()
	stdout, _ = out.take()
	contains(t, stdout, "\trestart: loomux-service restart web --machine box2")
}

// test_machine_refusals_name_the_providers_saved_machines
func TestMachineRefusalsNameTheProvidersSavedMachines(t *testing.T) {
	for _, name := range []string{"rex", "herdr"} {
		t.Run(name, func(t *testing.T) {
			home(t)
			svc, fake, _ := service(t)
			fake.name = name
			fake.Hosts = []shared.Host{host(name, "off", "h2", false, ptr("me@off"), nil)}
			unknown := map[string]string{
				"rex": "no Rex host 'nowhere' (rex hosts); adding one is the user's: rex hosts add nowhere " +
					"ssh://USER@HOST",
				"herdr": "no saved Herdr machine 'nowhere' (herdr machine list); saving one is the user's: herdr " +
					"machine add <ssh-target> --label nowhere"}[name]
			_, _, err := svc.machineRoute("nowhere")
			want(t, fmt.Sprint(err), unknown)
			_, _, err = svc.machineRoute("off")
			refused(t, err, fmt.Sprintf("the %s off is disabled", shared.HostKinds[name]))
		})
	}
}

// test_the_knobs_are_the_neutral_mux_service_names
func TestTheKnobsAreTheNeutralMuxServiceNames(t *testing.T) {
	home(t)
	os.Setenv("LOOMUX_SERVICE_STOP_S", "3")
	os.Setenv("LOOMUX_SERVICE_FAST_S", "9")
	svc, _, _ := service(t)
	want(t, []float64{Knob("STOP_S"), Knob("FAST_S")}, []float64{3, 9})
	env, err := svc.RunnerEnv()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, kv := range env {
		if kv.Key == "LOOMUX_SERVICE_STOP_S" || kv.Key == "LOOMUX_SERVICE_FAST_S" {
			got[kv.Key] = kv.Value
		}
	}
	want(t, got, map[string]string{"LOOMUX_SERVICE_STOP_S": "3", "LOOMUX_SERVICE_FAST_S": "9"})
}
