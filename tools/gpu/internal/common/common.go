// Package common is the GPU kits' shared generic layer (tools/gpu/lib/gpu_common.py): JSON objects, the shared model
// catalog (tools/gpu/catalog), the additive Pi provider merge, and the link-checked, locked, atomic writes of the
// installer and every kit's pi-sync. Never opens auth.json.
//
// A refusal is a *py.Exception of kind ValueError carrying the Python's message.
package common

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/gpu/internal/py"
	"github.com/whirmill/loomatic/tools/gpu/internal/pyjson"
)

// ValueError raises a ValueError with the Python's message.
func ValueError(format string, args ...any) { py.Raise("ValueError", format, args...) }

// OSError raises an OSError whose message is Python's str() of it ([Errno N] strerror: 'path').
func OSError(err error) {
	py.Raise("OSError", "%s", OSErrorText(err))
}

// OSErrorText is str(OSError) for a Go file error: "[Errno 2] No such file or directory: '/x'".
func OSErrorText(err error) string {
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		var errno syscall.Errno
		if errors.As(pathError.Err, &errno) {
			return fmt.Sprintf("[Errno %d] %s: %s", int(errno), Strerror(errno), py.Repr(pathError.Path))
		}
	}
	var linkError *os.LinkError
	if errors.As(err, &linkError) {
		var errno syscall.Errno
		if errors.As(linkError.Err, &errno) {
			return fmt.Sprintf("[Errno %d] %s: %s -> %s", int(errno), Strerror(errno), py.Repr(linkError.Old),
				py.Repr(linkError.New))
		}
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("[Errno %d] %s", int(errno), Strerror(errno))
	}
	return err.Error()
}

// Strerror is the C library's strerror text Python prints (Go's are lower-case).
func Strerror(errno syscall.Errno) string {
	text := errno.Error()
	if text == "" {
		return text
	}
	return strings.ToUpper(text[:1]) + text[1:]
}

// Exists is Path.exists(): the target exists (a dangling link does not).
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// IsFile is Path.is_file() (links followed).
func IsFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// IsDir is Path.is_dir() (links followed).
func IsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// IsSymlink is Path.is_symlink().
func IsSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&fs.ModeSymlink != 0
}

// ReadText is Path.read_text() (UTF-8, strict): an OSError, or a UnicodeDecodeError (a ValueError) on invalid UTF-8.
func ReadText(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		OSError(err)
	}
	if !utf8.Valid(data) {
		py.Raise("UnicodeDecodeError", "'utf-8' codec can't decode bytes in %s", path)
	}
	return string(data)
}

// ReadObject reads a JSON object (an absent file is {}): unreadable or invalid JSON names the file and suppresses
// its contents.
func ReadObject(path string) py.Object {
	if !Exists(path) {
		return py.NewObject()
	}
	data, err := os.ReadFile(path)
	var value any
	if err == nil && utf8.Valid(data) {
		value, err = pyjson.Loads(string(data))
	} else if err == nil {
		err = errors.New("invalid UTF-8")
	}
	if err != nil {
		ValueError("Cannot read JSON object: %s (contents suppressed)", path)
	}
	object, ok := value.(py.Object)
	if !ok {
		ValueError("Expected JSON object: %s", path)
	}
	return object
}

var (
	catalogName     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	catalogRepo     = regexp.MustCompile(`^[a-zA-Z0-9._-]+/[a-zA-Z0-9._-]+$`)
	revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// CatalogPath is LLM_CATALOG, else the kit's installed copy (<kit>/catalog.json), else the repository's
// (<kit>/catalog/catalog.json, the checkout's tools/gpu). kit is the generic layer's root: the directory above the
// lib/ its gpu_common.py was in.
func CatalogPath(environ map[string]string, kit string) string {
	if environ["LLM_CATALOG"] != "" {
		return environ["LLM_CATALOG"]
	}
	installed := filepath.Join(kit, "catalog.json")
	if Exists(installed) {
		return installed
	}
	return filepath.Join(kit, "catalog/catalog.json")
}

// LoadCatalog reads and validates the shared catalog: pinned checkpoints defined once for every kit (repo, revision,
// files with size and SHA-256, entry, Pi metadata).
func LoadCatalog(path string) py.Object {
	models := py.Get(ReadObject(path), "models")
	modelsObject, ok := models.(py.Object)
	if !ok || modelsObject.Len() == 0 {
		ValueError("LLM catalog: missing models")
	}
	for _, name := range modelsObject.Keys() {
		model, _ := modelsObject.Get(name)
		var files any
		if py.IsDict(model) {
			files = py.Get(model, "files")
		}
		if !catalogName.MatchString(name) || !catalogRepo.MatchString(py.Str(py.GetOr(model, "repo", ""))) ||
			!revisionPattern.MatchString(py.Str(py.GetOr(model, "revision", ""))) || !py.IsList(files) ||
			len(py.List(files)) == 0 {
			ValueError("LLM catalog model %s: needs repo, pinned revision and files", name)
		}
		var paths []any
		for _, item := range py.List(files) {
			path := py.Str(py.GetOr(item, "path", ""))
			bytes := py.Get(item, "bytes")
			if strings.HasPrefix(path, "/") || slices.Contains(strings.Split(path, "/"), "..") ||
				!sha256Pattern.MatchString(py.Str(py.GetOr(item, "sha256", ""))) || !py.IsIntOrBool(bytes) ||
				!py.Less(0, py.Item(item, "bytes")) {
				ValueError("LLM catalog model %s: invalid file entry", name)
			}
		}
		for _, item := range py.List(files) {
			paths = append(paths, py.Item(item, "path"))
		}
		pi := py.Get(model, "pi")
		if !py.Contains(paths, py.Get(model, "entry")) || !py.IsDict(pi) || !py.IsStr(py.Get(pi, "name")) {
			ValueError("LLM catalog model %s: entry must be one of its files; Pi metadata with a name required", name)
		}
	}
	return modelsObject
}

// SeedFields returns a copy of current with every field of defaults it lacks (nested objects filled the same way).
func SeedFields(current, defaults py.Object) py.Object {
	result := py.Copy(current).(py.Object)
	for _, key := range defaults.Keys() {
		value, _ := defaults.Get(key)
		existing, ok := result.Get(key)
		if !ok {
			result.Set(key, py.Copy(value))
			continue
		}
		valueObject, valueIsObject := value.(py.Object)
		existingObject, existingIsObject := existing.(py.Object)
		if valueIsObject && existingIsObject {
			result.Set(key, SeedFields(existingObject, valueObject))
		}
	}
	return result
}

// MergeModels fills the missing fields and models of provider name, never overwriting a local field or another
// provider (every kit merges its own: colab, vast, azure).
func MergeModels(current, desired py.Object, name string) py.Object {
	result := py.Copy(current).(py.Object)
	if !result.Has("providers") {
		result.Set("providers", py.NewObject())
	}
	providersValue, _ := result.Get("providers")
	providers, ok := providersValue.(py.Object)
	if !ok {
		ValueError("Pi providers must be an object")
	}
	if !providers.Has(name) {
		providers.Set(name, py.NewObject())
	}
	entryValue, _ := providers.Get(name)
	entry, ok := entryValue.(py.Object)
	if !ok {
		ValueError("Pi %s provider must be an object", name)
	}
	models := py.GetOr(entry, "models", []any{})
	list, isList := models.([]any)
	valid := isList
	if isList {
		for _, model := range list {
			if !py.IsDict(model) || !py.IsStr(py.Get(model, "id")) {
				valid = false
			}
		}
	}
	if !valid {
		ValueError("Pi %s models must have string IDs", name)
	}
	ids := map[string]bool{}
	for _, model := range list {
		ids[py.Get(model, "id").(string)] = true
	}
	if len(ids) != len(list) {
		ValueError("Duplicate Pi %s model IDs", name)
	}
	defaults := py.NewObject()
	for _, model := range py.List(py.Item(desired, "models")) {
		defaults.Set(py.Item(model, "id").(string), model)
	}
	merged := []any{}
	for _, model := range list {
		id := py.Get(model, "id").(string)
		seed, found := defaults.Get(id)
		if found {
			defaults.Delete(id)
		} else {
			seed = py.NewObject()
		}
		merged = append(merged, SeedFields(model.(py.Object), seed.(py.Object)))
	}
	for _, id := range defaults.Keys() {
		model, _ := defaults.Get(id)
		merged = append(merged, model)
	}
	rest := py.NewObject()
	for _, key := range desired.Keys() {
		if key != "models" {
			value, _ := desired.Get(key)
			rest.Set(key, value)
		}
	}
	seeded := SeedFields(entry, rest)
	providers.Set(name, seeded)
	seeded.Set("models", merged)
	return result
}

// AllowModels returns settings whose existing enabledModels scope also matches pattern (a Pi glob like vast/*):
// without an enabledModels list Pi offers every model, so none is created; local entries and order stay.
func AllowModels(settings py.Object, pattern string) py.Object {
	scope, ok := settings.Get("enabledModels")
	if !ok || scope == nil {
		return settings
	}
	list, isList := scope.([]any)
	if !isList {
		ValueError("Pi enabledModels must be an array")
	}
	if py.Contains(list, pattern) {
		return settings
	}
	result := settings.Copy()
	result.Set("enabledModels", append(append([]any{}, list...), pattern))
	return result
}

// SafeTarget fails closed on links, dangling and ancestor links included, and on a target that is no regular file.
func SafeTarget(path string) {
	if !filepath.IsAbs(path) {
		ValueError("Colab/Pi paths must be absolute")
	}
	for current := path; ; current = filepath.Dir(current) {
		if IsSymlink(current) {
			ValueError("Refusing symlinked Colab/Pi path: %s", current)
		}
		if current == filepath.Dir(current) {
			break
		}
	}
	if Exists(path) && !IsFile(path) {
		ValueError("Expected regular file: %s", path)
	}
}

// Fingerprint is the SHA-256 of a safe target, or "" when it does not exist (Python's None).
func Fingerprint(path string) string {
	SafeTarget(path)
	if !Exists(path) {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		OSError(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Unchecked is WritePrivate's expected value when the target is not compared (the Python's _UNCHECKED).
const Unchecked = "\x00unchecked"

// WritePrivate writes content atomically (a temporary file beside it, then a rename) with mode; unless expected is
// Unchecked the target must still have that fingerprint ("" = absent) before and after the temporary write.
func WritePrivate(path string, content []byte, mode os.FileMode, expected string) {
	SafeTarget(path)
	if expected != Unchecked && Fingerprint(path) != expected {
		ValueError("Colab target changed concurrently; retry with one writer: %s", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		OSError(err)
	}
	handle, err := os.CreateTemp(filepath.Dir(path), ".colab-*")
	if err != nil {
		OSError(err)
	}
	temporary := handle.Name()
	defer func() {
		if Exists(temporary) || IsSymlink(temporary) {
			_ = os.Remove(temporary)
		}
	}()
	_, err = handle.Write(content)
	if err == nil {
		err = handle.Chmod(mode)
	}
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		OSError(err)
	}
	if expected != Unchecked && Fingerprint(path) != expected {
		ValueError("Colab target changed concurrently; retry with one writer: %s", path)
	}
	if err := os.Rename(temporary, path); err != nil {
		OSError(err)
	}
}

// TempDir is tempfile.gettempdir(): TMPDIR, TEMP or TMP, else /tmp, /var/tmp, /usr/tmp, else the working directory;
// the first one a file can be created in, made absolute.
func TempDir(environ map[string]string) string {
	var candidates []string
	for _, name := range []string{"TMPDIR", "TEMP", "TMP"} {
		if environ[name] != "" {
			candidates = append(candidates, environ[name])
		}
	}
	candidates = append(candidates, "/tmp", "/var/tmp", "/usr/tmp")
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, cwd)
	}
	for _, dir := range candidates {
		if dir == "." {
			if cwd, err := os.Getwd(); err == nil {
				dir = cwd
			}
		}
		absolute, err := filepath.Abs(dir)
		if err != nil {
			continue
		}
		probe, err := os.CreateTemp(absolute, "tmp")
		if err != nil {
			continue
		}
		name := probe.Name()
		_ = probe.Close()
		_ = os.Remove(name)
		return absolute
	}
	py.Raise("FileNotFoundError", "[Errno 2] No usable temporary directory found in %s", py.Repr(candidates))
	return ""
}

// ConfigurationLock serializes the installer's and the kits' pi-sync writes to each root (one flock per root, the
// lock files kept: unlinking could split locks between waiting writers); release unlocks them. Another holder: a
// ValueError, no wait.
func ConfigurationLock(environ map[string]string, roots []string) (release func()) {
	unique := slices.Clone(roots)
	slices.Sort(unique)
	unique = slices.Compact(unique)
	var files []*os.File
	release = func() {
		for index := len(files) - 1; index >= 0; index-- {
			_ = files[index].Close()
		}
		files = nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			release()
			panic(recovered)
		}
	}()
	for _, root := range unique {
		sum := sha256.Sum256([]byte(root))
		lock := filepath.Join(TempDir(environ), "colab-llm-"+strconv.Itoa(os.Getuid())+"-"+hex.EncodeToString(sum[:])+".lock")
		handle, err := os.OpenFile(lock, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			OSError(err)
		}
		files = append(files, handle)
		if err := syscall.Flock(int(handle.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) {
				ValueError("Another Colab configuration writer is active; retry later")
			}
			OSError(err)
		}
	}
	return release
}

// DumpsIndent is json.dumps(value, indent=2) + "\n" (ASCII-escaped, as the Python wrote models.json).
func DumpsIndent(value any) []byte {
	text, err := pyjson.Dumps(value, jsonOptions(2))
	if err != nil {
		panic(err)
	}
	return []byte(text + "\n")
}
