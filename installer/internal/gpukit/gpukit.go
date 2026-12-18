// Package gpukit plans and applies an opt-in GPU kit component (colab-llm, vast-llm, azure-llm) from the one install
// spec, tools/gpu/install/kits.toml: the Python's tools/gpu/install/gpu_install.py and the gpu_common helpers it
// uses (link checks, locked and atomic writes, the additive Pi merge). The provider's Pi models (pi_models, the
// profile validation the launcher shares) stay in the provider's Python module until the gpu unit's port: Models runs
// it in an isolated python3 and reads its JSON.
package gpukit

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/whirmill/loomatic/installer/internal/hconfig"
	"github.com/whirmill/loomatic/installer/internal/paths"
	"github.com/whirmill/loomatic/installer/internal/picfg"
	"github.com/whirmill/loomatic/installer/internal/py"
	"github.com/whirmill/loomatic/installer/internal/runner"
)

// SpecPath is the install spec, relative to the repository.
const SpecPath = "tools/gpu/install/kits.toml"

// Error is a refusal (the Python's ValueError).
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func errorf(format string, args ...any) error { return &Error{fmt.Sprintf(format, args...)} }

// Spec is the parsed install spec.
type Spec struct{ data *py.Object }

// LoadSpec reads kits.toml from the repository.
func LoadSpec(repo string) (*Spec, error) {
	data, err := os.ReadFile(filepath.Join(repo, SpecPath))
	if err != nil {
		return nil, err
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return nil, err
	}
	return &Spec{table}, nil
}

// Kits is the kit names, in the spec's order.
func (s *Spec) Kits() []string { return py.Dict(s.data.Value("kits")).Keys() }

// Kit is a kit's table.
func (s *Spec) Kit(kit string) (*py.Object, error) {
	kits := py.Dict(s.data.Value("kits"))
	if !kits.Has(kit) {
		return nil, errorf("Unknown GPU kit %s (tools/gpu/install/kits.toml lists %s)", kit,
			strings.Join(kits.Keys(), ", "))
	}
	return py.Dict(kits.Value(kit)), nil
}

// Label is how the kit's messages name it.
func (s *Spec) Label(kit string) (string, error) {
	entry, err := s.Kit(kit)
	if err != nil {
		return "", err
	}
	return py.Str(entry.Value("label")), nil
}

// File is an installed file of a kit.
type File struct {
	Name, Source string
	Executable   bool
}

// Files is installed path (in the kit's code directory) -> source: its groups', then its own (a later one wins).
func (s *Spec) Files(kit string) ([]File, error) {
	entry, err := s.Kit(kit)
	if err != nil {
		return nil, err
	}
	groups := py.Dict(s.data.Value("groups"))
	var tables []*py.Object
	for _, name := range py.Iter(py.GetOr(entry, "groups", []any{})) {
		tables = append(tables, py.Dict(groups.Value(py.Str(name))))
	}
	tables = append(tables, entry)
	result := py.NewObject()
	for _, group := range tables {
		executable, _ := py.StringList(py.GetOr(group, "executable", []any{}))
		files := py.Dict(py.GetOr(group, "files", py.NewObject()))
		for _, name := range files.Keys() {
			result.Set(name, File{name, py.Str(files.Value(name)), slices.Contains(executable, name)})
		}
	}
	var out []File
	for _, name := range result.Keys() {
		out = append(out, result.Value(name).(File))
	}
	return out, nil
}

// CodeDir is the kit's code directory.
func CodeDir(home, kit string) string { return filepath.Join(home, ".local/share", kit) }

// AgentDir is Pi's agent directory (PI_CODING_AGENT_DIR, else ~/.pi/agent).
func AgentDir(home string, environ paths.Environ) (string, error) {
	agent := filepath.Join(home, ".pi/agent")
	if value, _ := paths.Lookup(environ, "PI_CODING_AGENT_DIR"); value != "" {
		agent = value
		if value == "~" || strings.HasPrefix(value, "~/") {
			if base, ok := paths.Lookup(environ, "HOME"); ok {
				agent = base + value[1:]
			} else {
				agent = paths.ExpandUser(value)
			}
		}
	}
	if !filepath.IsAbs(agent) || slices.Contains(strings.Split(agent, "/"), "..") {
		return "", errorf("PI_CODING_AGENT_DIR must be an absolute path without '..'")
	}
	return agent, nil
}

// ReadObject is a JSON object file ({} when missing).
func ReadObject(path string) (*py.Object, error) {
	if _, err := os.Stat(path); err != nil {
		return py.NewObject(), nil
	}
	data, err := os.ReadFile(path)
	var value any
	if err == nil {
		value, err = py.Loads(string(data))
	}
	if err != nil {
		return nil, errorf("Cannot read JSON object: %s (contents suppressed)", path)
	}
	object, ok := value.(*py.Object)
	if !ok {
		return nil, errorf("Expected JSON object: %s", path)
	}
	return object, nil
}

func readReceipt(code, name string) (*py.Object, error) {
	receipt, err := ReadObject(filepath.Join(code, paths.ReceiptName))
	if err != nil {
		return nil, err
	}
	hashes, ok := py.AsDict(py.GetOr(receipt, "files", py.NewObject()))
	if !ok {
		return nil, errorf("Invalid %s ownership receipt", name)
	}
	return hashes, nil
}

func packageTargets(agent string) []string {
	var out []string
	for _, name := range gpuPackage() {
		out = append(out, filepath.Join(agent, "packages/pi-gpu", name))
	}
	return out
}

func gpuPackage() []string {
	for _, pkg := range picfg.PackageFiles {
		if pkg.Name == "pi-gpu" {
			return pkg.Files
		}
	}
	return nil
}

type retiredPath struct{ key, path string }

func (s *Spec) retired(home, kit string, environ paths.Environ) ([]retiredPath, error) {
	entry, err := s.Kit(kit)
	if err != nil {
		return nil, err
	}
	agent, err := AgentDir(home, environ)
	if err != nil {
		return nil, err
	}
	var out []retiredPath
	for _, name := range py.Iter(py.GetOr(entry, "retired", []any{})) {
		out = append(out, retiredPath{"code/" + py.Str(name), filepath.Join(CodeDir(home, kit), py.Str(name))})
	}
	for _, name := range py.Iter(py.Dict(s.data.Value("package")).Value("retired")) {
		out = append(out, retiredPath{"package/" + py.Str(name), filepath.Join(agent, "packages/pi-gpu", py.Str(name))})
	}
	return out, nil
}

// FormerDirs is the home-relative directories of the kit's former name, if it was renamed.
func (s *Spec) FormerDirs(kit string) ([]string, error) {
	entry, err := s.Kit(kit)
	if err != nil {
		return nil, err
	}
	old := py.Str(py.GetOr(py.Dict(py.GetOr(entry, "renamed", py.NewObject())), "from", ""))
	if old == "" {
		return nil, nil
	}
	return []string{".local/state/" + old, ".local/share/" + old, ".config/" + old}, nil
}

// Paths is every path the kit's plan reads or writes.
func (s *Spec) Paths(repo, home, kit string, environ paths.Environ) ([]string, error) {
	entry, err := s.Kit(kit)
	if err != nil {
		return nil, err
	}
	code := CodeDir(home, kit)
	agent, err := AgentDir(home, environ)
	if err != nil {
		return nil, err
	}
	files, err := s.Files(kit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, file := range files {
		out = append(out, filepath.Join(code, file.Name))
	}
	out = append(out, filepath.Join(code, paths.ReceiptName), filepath.Join(home, ".local/bin", kit))
	for _, seed := range py.Iter(py.GetOr(entry, "seeds", []any{})) {
		out = append(out, filepath.Join(home, py.Str(py.Dict(seed).Value("target"))))
	}
	out = append(out, filepath.Join(agent, "models.json"), filepath.Join(agent, "settings.json"))
	out = append(out, packageTargets(agent)...)
	if entry.Has("secret") {
		out = append(out, filepath.Join(home, py.Str(py.Dict(entry.Value("secret")).Value("target"))))
	}
	retired, err := s.retired(home, kit, environ)
	if err != nil {
		return nil, err
	}
	for _, item := range retired {
		out = append(out, item.path)
	}
	return out, nil
}

// SafeTarget fails closed on links, including dangling links and ancestor links.
func SafeTarget(path string) error {
	if !filepath.IsAbs(path) {
		return errorf("Colab/Pi paths must be absolute")
	}
	for current := path; ; current = filepath.Dir(current) {
		if info, err := os.Lstat(current); err == nil && info.Mode()&fs.ModeSymlink != 0 {
			return errorf("Refusing symlinked Colab/Pi path: %s", current)
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return errorf("Expected regular file: %s", path)
	}
	return nil
}

// Fingerprint is a file's SHA-256 (nil when missing), after SafeTarget.
func Fingerprint(path string) (*string, error) {
	if err := SafeTarget(path); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	digest := sha256Hex(data)
	return &digest, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sameFingerprint(left, right *string) bool {
	return (left == nil) == (right == nil) && (left == nil || *left == *right)
}

// Lock is a held configuration lock.
type Lock struct{ descriptors []int }

// Release closes the lock files (their inodes stay: unlinking could split locks between waiting writers).
func (l *Lock) Release() {
	for index := len(l.descriptors) - 1; index >= 0; index-- {
		syscall.Close(l.descriptors[index])
	}
}

// ConfigurationLock serializes our installers and pi-sync on each root (one lock file per root in the temporary
// directory); a held one is a refusal, never a wait.
func ConfigurationLock(roots []string) (*Lock, error) {
	unique := slices.Clone(roots)
	sort.Strings(unique)
	unique = slices.Compact(unique)
	lock := &Lock{}
	for _, root := range unique {
		path := filepath.Join(os.TempDir(), fmt.Sprintf("colab-llm-%d-%s.lock", os.Getuid(), sha256Hex([]byte(root))))
		fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0o600)
		if err != nil {
			lock.Release()
			return nil, err
		}
		lock.descriptors = append(lock.descriptors, fd)
		if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			lock.Release()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, errorf("Another Colab configuration writer is active; retry later")
			}
			return nil, err
		}
	}
	return lock, nil
}

// WritePrivate writes content atomically with mode after SafeTarget; with expected, the target must still hold that
// fingerprint before and after staging.
func WritePrivate(path string, content []byte, mode os.FileMode, expected **string) error {
	if err := SafeTarget(path); err != nil {
		return err
	}
	check := func() error {
		if expected == nil {
			return nil
		}
		current, err := Fingerprint(path)
		if err != nil {
			return err
		}
		if !sameFingerprint(current, *expected) {
			return errorf("Colab target changed concurrently; retry with one writer: %s", path)
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	handle, err := os.CreateTemp(filepath.Dir(path), ".colab-")
	if err != nil {
		return err
	}
	temporary := handle.Name()
	defer os.Remove(temporary)
	if _, err := handle.Write(content); err != nil {
		handle.Close()
		return err
	}
	if err := handle.Chmod(mode); err != nil {
		handle.Close()
		return err
	}
	if err := handle.Close(); err != nil {
		return err
	}
	if err := check(); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func seedFields(current, defaults *py.Object) *py.Object {
	result := py.DeepCopy(current).(*py.Object)
	for _, key := range defaults.Keys() {
		value := defaults.Value(key)
		if !result.Has(key) {
			result.Set(key, py.DeepCopy(value))
		} else if valueDict, ok := value.(*py.Object); ok {
			if resultDict, ok := result.Value(key).(*py.Object); ok {
				result.Set(key, seedFields(resultDict, valueDict))
			}
		}
	}
	return result
}

// MergeModels fills missing fields and models of provider name, never overwriting local fields or other providers.
func MergeModels(current, desired *py.Object, name string) (*py.Object, error) {
	result := py.DeepCopy(current).(*py.Object)
	providers, ok := result.SetDefault("providers", py.NewObject()).(*py.Object)
	if !ok {
		return nil, errorf("Pi providers must be an object")
	}
	entry, ok := providers.SetDefault(name, py.NewObject()).(*py.Object)
	if !ok {
		return nil, errorf("Pi %s provider must be an object", name)
	}
	models, isList := py.GetOr(entry, "models", []any{}).([]any)
	seen := map[string]bool{}
	for _, model := range models {
		object, ok := model.(*py.Object)
		id, isText := object.Value("id").(string)
		if !ok || !isText {
			isList = false
			break
		}
		seen[id] = true
	}
	if !isList {
		return nil, errorf("Pi %s models must have string IDs", name)
	}
	if len(seen) != len(models) {
		return nil, errorf("Duplicate Pi %s model IDs", name)
	}
	defaults := py.NewObject()
	for _, model := range py.Iter(desired.Value("models")) {
		defaults.Set(py.Str(py.Dict(model).Value("id")), model)
	}
	var merged []any
	for _, model := range models {
		object := model.(*py.Object)
		id := object.Value("id").(string)
		seed := py.NewObject()
		if defaults.Has(id) {
			seed = py.Dict(defaults.Pop(id))
		}
		merged = append(merged, seedFields(object, seed))
	}
	for _, id := range defaults.Keys() {
		merged = append(merged, defaults.Value(id))
	}
	if merged == nil {
		merged = []any{}
	}
	rest := py.NewObject()
	for _, key := range desired.Keys() {
		if key != "models" {
			rest.Set(key, desired.Value(key))
		}
	}
	seeded := seedFields(entry, rest)
	seeded.Set("models", merged)
	providers.Set(name, seeded)
	return result, nil
}

// AllowModels is settings whose existing enabledModels scope also matches pattern.
func AllowModels(settings *py.Object, pattern string) (*py.Object, error) {
	if !settings.Has("enabledModels") || settings.Value("enabledModels") == nil {
		return settings, nil
	}
	scope, ok := settings.Value("enabledModels").([]any)
	if !ok {
		return nil, errorf("Pi enabledModels must be an array")
	}
	if slices.ContainsFunc(scope, func(item any) bool { return py.Equal(item, pattern) }) {
		return settings, nil
	}
	result := settings.Copy()
	result.Set("enabledModels", append(slices.Clone(scope), pattern))
	return result, nil
}

// live is what in a former state directory belongs to something still running: a job record or a socket.
func live(root string) []string {
	var found []string
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == root {
			return nil
		}
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return nil
		}
		name := filepath.Base(path)
		if info.Mode()&fs.ModeSocket != 0 || (filepath.Dir(path) == root && strings.HasPrefix(name, "job-") &&
			filepath.Ext(name) == ".json") {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// Move is one planned move of a renamed kit's directory.
type Move struct{ Old, New string }

// Migrate moves a renamed kit's former directories to its names before it syncs.
func (s *Spec) Migrate(home, kit string, dryRun bool, log func(string)) ([]Move, error) {
	formers, err := s.FormerDirs(kit)
	if err != nil || len(formers) == 0 {
		return nil, err
	}
	entry, _ := s.Kit(kit)
	renamed := py.Dict(entry.Value("renamed"))
	oldName := py.Str(renamed.Value("from"))
	name, _ := s.Label(kit)
	var moves []Move
	for _, relative := range formers {
		old := filepath.Join(home, relative)
		newPath := filepath.Join(filepath.Dir(old), strings.ReplaceAll(filepath.Base(old), oldName, kit))
		info, err := os.Lstat(old)
		if err != nil {
			continue
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return nil, errorf("Not moving %s (a symlink or not a directory) to %s: move or remove it by hand", old,
				newPath)
		}
		if _, err := os.Lstat(newPath); err == nil {
			return nil, errorf("Both %s and %s exist (the %s kit is %s now): keep one, merging by hand what you need "+
				"(the SSH key in state/ssh, profiles, records), then sync again", old, newPath, name, kit)
		}
		if strings.HasPrefix(relative, ".local/state/") {
			if found := live(old); len(found) > 0 {
				var shown []string
				for _, item := range found[:min(3, len(found))] {
					rel, _ := filepath.Rel(old, item)
					shown = append(shown, rel)
				}
				return nil, errorf("%s still holds %s: stop the %s job and close the tunnel first (%s; an SSH control "+
					"socket ends within 15 min), then sync again", old, strings.Join(shown, ", "), name,
					py.Str(renamed.Value("stop")))
			}
		}
		moves = append(moves, Move{old, newPath})
	}
	for _, move := range moves {
		verb := "Moving"
		if dryRun {
			verb = "Would move"
		}
		log(fmt.Sprintf("%s %s to %s (the %s kit is %s now)", verb, move.Old, move.New, name, kit))
		if !dryRun {
			if err := os.Rename(move.Old, move.New); err != nil {
				return nil, err
			}
		}
	}
	return moves, nil
}

// Write is one planned change: content written with mode, or the file removed when Remove.
type Write struct {
	Path     string
	Content  []byte
	Remove   bool
	Mode     os.FileMode
	Previous *string
}

// ModelsFunc renders the provider's Pi models (the provider module's pi_models).
type ModelsFunc func(repo, home, kit string, port string) (*py.Object, error)

// PythonModels runs the provider module's pi_models(repo, home, port) in an isolated python3 from the checkout and
// reads its JSON: the profile validation stays the launcher's own until the gpu unit's Go port.
func PythonModels(python string, environ []string) ModelsFunc {
	return func(repo, home, kit, port string) (*py.Object, error) {
		spec, err := LoadSpec(repo)
		if err != nil {
			return nil, err
		}
		entry, err := spec.Kit(kit)
		if err != nil {
			return nil, err
		}
		lib := filepath.Join(repo, "tools/gpu/providers", py.Str(entry.Value("provider")), "lib")
		code := "import json, sys\nfrom pathlib import Path\nsys.path.insert(0, sys.argv[1])\n" +
			"sys.path.insert(0, sys.argv[2])\nmodule = __import__(sys.argv[3])\n" +
			"print(json.dumps(module.pi_models(Path(sys.argv[4]), Path(sys.argv[5]), sys.argv[6])))\n"
		command := exec.Command(python, "-I", "-B", "-c", code, filepath.Join(repo, "tools/gpu/lib"), lib,
			py.Str(entry.Value("models")), repo, home, port)
		command.Env = environ
		var stderr strings.Builder
		command.Stderr = &stderr
		output, err := command.Output()
		if err != nil {
			lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			last := lines[len(lines)-1]
			if _, message, ok := strings.Cut(last, "ValueError: "); ok {
				return nil, errorf("%s", message)
			}
			return nil, errorf("%s's Pi models (%s.pi_models) failed: %s", kit, py.Str(entry.Value("models")), last)
		}
		value, err := py.Loads(string(output))
		if err != nil {
			return nil, err
		}
		object, ok := value.(*py.Object)
		if !ok {
			return nil, errorf("%s's Pi models are not a JSON object", kit)
		}
		return object, nil
	}
}

// DefaultModels is PythonModels on the first python3 on PATH that runs Python 3.11+.
func DefaultModels(environ []string) ModelsFunc {
	return func(repo, home, kit, port string) (*py.Object, error) {
		path, _ := paths.Lookup(paths.ListEnviron(environ), "PATH")
		python := hconfig.BootstrapPython(path)
		if python == "" {
			return nil, errorf("the %s kit's Pi models need python3 (3.11 or newer) on PATH until the gpu unit's Go "+
				"port", kit)
		}
		return PythonModels(python, environ)(repo, home, kit, port)
	}
}

type desiredFile struct {
	key, target string
	content     []byte
	mode        os.FileMode
}

// Plan lists the kit's writes (and removals) without touching anything.
func (s *Spec) Plan(repo, home, kit string, env []string, models ModelsFunc) ([]Write, error) {
	environ := paths.ListEnviron(env)
	entry, err := s.Kit(kit)
	if err != nil {
		return nil, err
	}
	name := py.Str(entry.Value("label"))
	code := CodeDir(home, kit)
	agent, err := AgentDir(home, environ)
	if err != nil {
		return nil, err
	}
	all, err := s.Paths(repo, home, kit, environ)
	if err != nil {
		return nil, err
	}
	before := map[string]*string{}
	repoReal := resolve(repo)
	for _, path := range all {
		if err := SafeTarget(path); err != nil {
			return nil, err
		}
		if before[path], err = Fingerprint(path); err != nil {
			return nil, err
		}
		if resolved := resolve(path); resolved == repoReal || strings.HasPrefix(resolved, repoReal+"/") {
			return nil, errorf("%s target must not be inside the repository", name)
		}
	}
	formers, _ := s.FormerDirs(kit)
	receiptDir := code
	if len(formers) > 0 {
		former := filepath.Join(home, formers[1])
		info, err := os.Lstat(former)
		_, codeErr := os.Stat(code)
		if codeErr != nil && err == nil && info.IsDir() {
			receiptDir = former
		}
	}
	hashes, err := readReceipt(receiptDir, name)
	if err != nil {
		return nil, err
	}
	port := py.Iter(entry.Value("port"))
	portValue, ok := paths.Lookup(environ, py.Str(port[0]))
	if !ok {
		portValue = py.Str(port[1])
	}
	provider, err := models(repo, home, kit, portValue)
	if err != nil {
		return nil, err
	}
	files, err := s.Files(kit)
	if err != nil {
		return nil, err
	}
	var desired []desiredFile
	for _, file := range files {
		content, err := os.ReadFile(filepath.Join(repo, file.Source))
		if err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		if file.Executable {
			mode = 0o755
		}
		desired = append(desired, desiredFile{"code/" + file.Name, filepath.Join(code, file.Name), content, mode})
	}
	launcher := "#!/usr/bin/env bash\n# Managed " + kit + " launcher by loomatic.\nexec " +
		runner.Quote(filepath.Join(code, kit)) + " \"$@\"\n"
	desired = append(desired, desiredFile{"launcher", filepath.Join(home, ".local/bin", kit), []byte(launcher), 0o755})
	for _, file := range gpuPackage() {
		content, err := os.ReadFile(filepath.Join(repo, picfg.PackagesSource, "pi-gpu", file))
		if err != nil {
			return nil, err
		}
		desired = append(desired, desiredFile{"package/" + file, filepath.Join(agent, "packages/pi-gpu", file),
			content, 0o644})
	}
	var writes []Write
	newHashes := py.NewObject()
	desiredKeys := map[string]bool{}
	for _, item := range desired {
		desiredKeys[item.key] = true
		digest := sha256Hex(item.content)
		newHashes.Set(item.key, digest)
		if _, err := os.Stat(item.target); err == nil {
			data, err := os.ReadFile(item.target)
			if err != nil {
				return nil, err
			}
			current := sha256Hex(data)
			if current == digest {
				continue
			}
			if !py.Equal(current, hashes.Value(item.key)) {
				return nil, errorf("Preserving modified/unmanaged %s file; reconcile manually: %s", name, item.target)
			}
		}
		writes = append(writes, Write{Path: item.target, Content: item.content, Mode: item.mode})
	}
	retired, err := s.retired(home, kit, environ)
	if err != nil {
		return nil, err
	}
	for _, item := range retired {
		if desiredKeys[item.key] {
			continue
		}
		if info, err := os.Stat(item.path); err == nil && info.Mode().IsRegular() {
			data, err := os.ReadFile(item.path)
			if err == nil && py.Equal(sha256Hex(data), hashes.Value(item.key)) {
				writes = append(writes, Write{Path: item.path, Remove: true, Mode: 0o600})
			}
		}
	}
	for _, seed := range py.Iter(py.GetOr(entry, "seeds", []any{})) {
		table := py.Dict(seed)
		target := filepath.Join(home, py.Str(table.Value("target")))
		unless := table.Has("unless") && exists(filepath.Join(home, py.Str(table.Value("unless"))))
		if !exists(target) && !unless {
			content, err := os.ReadFile(filepath.Join(repo, py.Str(table.Value("source"))))
			if err != nil {
				return nil, err
			}
			writes = append(writes, Write{Path: target, Content: content, Mode: 0o600})
		}
	}
	providerName := py.Str(entry.Value("provider"))
	settings := filepath.Join(agent, "settings.json")
	currentSettings, err := ReadObject(settings)
	if err != nil {
		return nil, err
	}
	enabled, err := picfg.EnableGPUKit(currentSettings, providerName)
	if err != nil {
		return nil, &Error{err.Error()}
	}
	mergedSettings, err := AllowModels(enabled, providerName+"/*")
	if err != nil {
		return nil, err
	}
	if !py.Equal(mergedSettings, currentSettings) {
		writes = append(writes, Write{Path: settings, Content: []byte(py.MustDumps(mergedSettings,
			py.DumpOptions{Indent: 2}) + "\n"), Mode: 0o600})
	}
	modelsPath := filepath.Join(agent, "models.json")
	currentModels, err := ReadObject(modelsPath)
	if err != nil {
		return nil, err
	}
	merged, err := MergeModels(currentModels, provider, providerName)
	if err != nil {
		return nil, err
	}
	if !py.Equal(merged, currentModels) {
		writes = append(writes, Write{Path: modelsPath, Content: []byte(py.MustDumps(merged,
			py.DumpOptions{Indent: 2}) + "\n"), Mode: 0o600})
	}
	if entry.Has("secret") {
		// The environment or secrets.zsh is the source of truth; never in the receipt or any log line.
		secret := py.Dict(entry.Value("secret"))
		secretName := py.Str(secret.Value("name"))
		loaded, err := picfg.LoadSecrets(home, []string{secretName}, py.Str(secret.Value("label")), env)
		if err != nil {
			return nil, &Error{err.Error()}
		}
		value := ""
		for _, item := range loaded {
			if item.Name == secretName {
				value = item.Value
			}
		}
		key := filepath.Join(home, py.Str(secret.Value("target")))
		if value != "" {
			data, readErr := os.ReadFile(key)
			info, statErr := os.Stat(key)
			if readErr != nil || statErr != nil || strings.TrimSpace(string(data)) != value ||
				info.Mode().Perm() != 0o600 {
				writes = append(writes, Write{Path: key, Content: []byte(value), Mode: 0o600})
			}
		}
	}
	receipt := []byte(py.MustDumps(py.NewObject().Set("files", newHashes), py.DumpOptions{Indent: 2,
		SortKeys: true}) + "\n")
	receiptPath := filepath.Join(code, paths.ReceiptName)
	if current, err := os.ReadFile(receiptPath); err != nil || string(current) != string(receipt) {
		writes = append(writes, Write{Path: receiptPath, Content: receipt, Mode: 0o600})
	}
	for path, value := range before {
		current, err := Fingerprint(path)
		if err != nil {
			return nil, err
		}
		if !sameFingerprint(current, value) {
			return nil, errorf("%s targets changed while planning; retry with one writer", name)
		}
	}
	for index := range writes {
		writes[index].Previous = before[writes[index].Path]
	}
	return writes, nil
}

// Apply writes the plan: the complete plan is checked before the first write, then each target again at replacement.
func (s *Spec) Apply(writes []Write, kit string) error {
	name := "GPU kit"
	if kit != "" {
		var err error
		if name, err = s.Label(kit); err != nil {
			return err
		}
	}
	for _, item := range writes {
		current, err := Fingerprint(item.Path)
		if err != nil {
			return err
		}
		if !sameFingerprint(current, item.Previous) {
			return errorf("%s target changed since planning; retry with one writer: %s", name, item.Path)
		}
	}
	for _, item := range writes {
		if item.Remove {
			current, err := Fingerprint(item.Path)
			if err != nil {
				return err
			}
			if !sameFingerprint(current, item.Previous) {
				return errorf("%s target changed concurrently; retry with one writer: %s", name, item.Path)
			}
			if err := os.Remove(item.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			_ = os.Remove(filepath.Dir(item.Path)) // a retired extension's directory, once empty
			continue
		}
		previous := item.Previous
		if err := WritePrivate(item.Path, item.Content, item.Mode, &previous); err != nil {
			return err
		}
	}
	return nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// resolve is Path.resolve() (non-strict).
func resolve(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolve(parent), filepath.Base(path))
}
