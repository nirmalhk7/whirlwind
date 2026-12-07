package verification

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"

	"whirlwind/internal/model"
)

const (
	qualityInstallationDebugSuffix = "-installation-debug-files"
)

const qualityRuntimeByteLimit = int64(512 << 20)
const qualityRuntimeFileLimit = 100000

var qualityPackageDirectory = regexp.MustCompile(`^(.+)-([a-f0-9]{8,64})$`)
var qualityCatalogHashPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

func isQltyCheckCommand(command []string) bool {
	return len(command) > 1 && filepath.Base(command[0]) == "qlty" && (command[1] == "check" || command[1] == "smells")
}

func hashQltyExecutable(executable string) (string, error) {
	return hashQltyExecutableInPath(executable, os.Getenv("PATH"))
}

func hashQltyExecutableInPath(executable, pathValue string) (string, error) {
	return hashQltyExecutableAt(executable, pathValue, "")
}

func hashQltyExecutableAt(executable, pathValue, cwd string) (string, error) {
	path := executable
	var err error
	if !filepath.IsAbs(path) {
		path, err = lookPathInCWD(path, pathValue, cwd)
	}
	if err != nil {
		return "", fmt.Errorf("locate executed Qlty binary: %w", err)
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("resolve executed Qlty binary: %w", err)
	}
	hash, _, err := hashRegularFile(path, 256<<20)
	return hash, err
}

func lookPathInCWD(executable, pathValue, cwd string) (string, error) {
	if strings.ContainsRune(executable, filepath.Separator) {
		if !filepath.IsAbs(executable) && cwd != "" {
			return filepath.Join(cwd, executable), nil
		}
		return executable, nil
	}
	for _, directory := range filepath.SplitList(pathValue) {
		if directory == "" {
			directory = "."
		}
		if !filepath.IsAbs(directory) && cwd != "" {
			directory = filepath.Join(cwd, directory)
		}
		candidate := filepath.Join(directory, executable)
		info, err := os.Stat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s not found in command PATH", executable)
}

func captureQualityIdentity(output, runtimeDir, executable string, snapshot *model.QualitySnapshot, expectedBinarySHA256 string) (*model.QualityIdentity, error) {
	catalogHash := ""
	if snapshot != nil {
		catalogHash, _ = HashQltyPluginCatalog(snapshot.PluginCatalog)
	}
	return captureQualityIdentityWithCatalog(output, runtimeDir, executable, snapshot, expectedBinarySHA256, catalogHash)
}

func captureQualityIdentityWithCatalog(output, runtimeDir, executable string, snapshot *model.QualitySnapshot, expectedBinarySHA256, observedCatalogHash string) (*model.QualityIdentity, error) {
	return captureQualityIdentityWithCatalogPath(output, runtimeDir, executable, snapshot, expectedBinarySHA256, observedCatalogHash, os.Getenv("PATH"))
}

func captureQualityIdentityWithCatalogPath(output, runtimeDir, executable string, snapshot *model.QualitySnapshot, expectedBinarySHA256, observedCatalogHash, pathValue string) (*model.QualityIdentity, error) {
	if err := validateQualityIdentityInput(output, runtimeDir, snapshot); err != nil {
		return nil, err
	}
	version, err := qltyReportVersion(output)
	if err != nil {
		return nil, err
	}
	return captureQltyIdentityForVersion(version, runtimeDir, executable, snapshot, expectedBinarySHA256, observedCatalogHash, pathValue)
}

func captureQltyIdentityForVersion(version, runtimeDir, executable string, snapshot *model.QualitySnapshot, expectedBinarySHA256, observedCatalogHash, pathValue string) (*model.QualityIdentity, error) {
	if err := validateFrozenRuleSources(snapshot.Files); err != nil {
		return nil, err
	}
	qltyHash, err := hashQltyExecutableInPath(executable, pathValue)
	if err != nil {
		return nil, fmt.Errorf("hash Qlty binary: %w", err)
	}
	if expectedBinarySHA256 != "" && qltyHash != expectedBinarySHA256 {
		return nil, errors.New("executed Qlty binary changed during scan")
	}
	configurationHash, catalogHash, err := observedQltyConfiguration(snapshot, observedCatalogHash)
	if err != nil {
		return nil, err
	}
	installation, err := observeQltyInstallation(runtimeDir, snapshot)
	if err != nil {
		return nil, err
	}
	identity := &model.QualityIdentity{Version: 1, QltyVersion: version, QltyBinarySHA256: qltyHash, ConfigurationHash: configurationHash, ToolRuntimeHash: installation.hash, PluginCatalogHash: catalogHash, ToolRuntimePath: installation.path, Tools: installation.tools}
	if err := identity.Validate(); err != nil {
		return nil, err
	}
	return identity, nil
}

func observedQltyConfiguration(snapshot *model.QualitySnapshot, observedCatalogHash string) (string, string, error) {
	configurationHash, err := qualityConfigurationHash(snapshot.Files)
	if err != nil {
		return "", "", err
	}
	catalogHash := observedCatalogHash
	if snapshot.Identity != nil {
		catalogHash = snapshot.Identity.PluginCatalogHash
	} else if !qualityCatalogHashPattern.MatchString(catalogHash) {
		return "", "", errors.New("effective Qlty plugin catalog was not verified")
	}
	return configurationHash, catalogHash, nil
}

type qltyInstallationEvidence struct {
	hash, path string
	tools      []model.QualityToolIdentity
}

func observeQltyInstallation(runtimeDir string, snapshot *model.QualitySnapshot) (qltyInstallationEvidence, error) {
	toolRoot := filepath.Join(runtimeDir, "home", ".qlty", "cache", "tools")
	tools, err := installedQualityTools(toolRoot)
	if err != nil {
		return qltyInstallationEvidence{}, err
	}
	runtimeHash, err := hashQualityTree(toolRoot)
	if err != nil {
		return qltyInstallationEvidence{}, fmt.Errorf("hash installed Qlty scanner runtime: %w", err)
	}
	runtimeIdentityPath, err := filepath.EvalSymlinks(toolRoot)
	if err != nil {
		return qltyInstallationEvidence{}, fmt.Errorf("resolve installed Qlty scanner runtime path: %w", err)
	}
	if snapshot.Identity != nil {
		runtimeIdentityPath = snapshot.Identity.ToolRuntimePath
	}
	return qltyInstallationEvidence{hash: runtimeHash, path: runtimeIdentityPath, tools: tools}, nil
}

// HashQltyPluginCatalog returns a stable digest of the effective plugin
// definitions reported by `qlty config show --no-upgrade-check`.
func HashQltyPluginCatalog(output []byte) (string, error) {
	if len(output) == 0 || len(output) > 4<<20 {
		return "", errors.New("missing or oversized Qlty plugin catalog evidence")
	}
	var document yaml.Node
	if err := yaml.Unmarshal(output, &document); err != nil || len(document.Content) != 1 {
		return "", errors.New("invalid YAML in Qlty plugin catalog")
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return "", errors.New("missing mapping root in Qlty plugin catalog")
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "plugins" {
			plugins := root.Content[i+1]
			canonicalizeQltyCatalogNode(plugins)
			canonical, err := yaml.Marshal(plugins)
			if err != nil || len(canonical) == 0 {
				return "", errors.New("empty or invalid Qlty plugin catalog")
			}
			hash := sha256.Sum256(canonical)
			return hex.EncodeToString(hash[:]), nil
		}
	}
	return "", errors.New("missing effective plugins catalog in Qlty config output")
}

func canonicalizeQltyCatalogNode(node *yaml.Node) {
	for _, child := range node.Content {
		canonicalizeQltyCatalogNode(child)
	}
	if node.Kind != yaml.MappingNode {
		return
	}
	pairs := make([][2]*yaml.Node, 0, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		pairs = append(pairs, [2]*yaml.Node{node.Content[i], node.Content[i+1]})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i][0].Value < pairs[j][0].Value })
	node.Content = node.Content[:0]
	for _, pair := range pairs {
		node.Content = append(node.Content, pair[0], pair[1])
	}
}

var remoteRuleReference = regexp.MustCompile(`(?i)(https?://|git@)`)
var astGrepRemoteRuleReference = regexp.MustCompile(`(?im)^\s*(?:config|configs|include)\s*:\s*["']?(?:https?://|git@)`)

func validateFrozenRuleSources(files map[string]string) error {
	for path, content := range files {
		if strings.HasPrefix(path, ".qlty/") && remoteRuleReference.MatchString(content) {
			return errors.New("external Qlty sources and remote rule references cannot be frozen; use approved local rule files")
		}
		if path == "sgconfig.yml" && astGrepRemoteRuleReference.MatchString(content) {
			return errors.New("ast-grep configuration contains a remote rule reference; freeze rules locally")
		}
	}
	return nil
}

func qltyReportVersion(output string) (string, error) {
	var report struct {
		Version string `json:"version"`
		Runs    []struct {
			Tool struct {
				Driver struct {
					Name            string `json:"name"`
					Version         string `json:"version"`
					SemanticVersion string `json:"semanticVersion"`
				} `json:"driver"`
			} `json:"tool"`
		} `json:"runs"`
	}
	if err := json.Unmarshal([]byte(output), &report); err != nil || report.Version != "2.1.0" || len(report.Runs) == 0 {
		return "", errors.New("missing complete runtime version evidence in Qlty SARIF")
	}
	version := ""
	for _, run := range report.Runs {
		driver := run.Tool.Driver
		if driver.Name != "qlty" || strings.TrimSpace(driver.Version) == "" || strings.TrimSpace(driver.SemanticVersion) == "" || strings.ContainsAny(driver.Version+driver.SemanticVersion, "\x00\r\n") {
			return "", errors.New("missing driver version in Qlty SARIF")
		}
		if version != "" && version != driver.Version {
			return "", errors.New("incompatible driver versions in Qlty SARIF")
		}
		version = driver.Version
	}
	return version, nil
}

func qualityConfigurationHash(files map[string]string) (string, error) {
	if len(files) == 0 || len(files) > 32 {
		return "", errors.New("frozen quality configuration is missing")
	}
	paths := make([]string, 0, len(files))
	for path, content := range files {
		if !model.QualityConfigurationPathAllowed(path) || content == "" || len(content) > 1<<20 {
			return "", errors.New("invalid frozen quality configuration identity input")
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	hash := sha256.New()
	for _, path := range paths {
		_, _ = io.WriteString(hash, path)
		_, _ = hash.Write([]byte{0})
		_, _ = io.WriteString(hash, files[path])
		_, _ = hash.Write([]byte{0})
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func installedQualityTools(root string) ([]model.QualityToolIdentity, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read installed Qlty scanner runtimes: %w", err)
	}
	tools := []model.QualityToolIdentity{}
	for _, toolEntry := range entries {
		if !toolEntry.IsDir() || strings.HasSuffix(toolEntry.Name(), qualityInstallationDebugSuffix) {
			continue
		}
		packages, err := installedQualityPackages(root, toolEntry.Name())
		if err != nil {
			return nil, err
		}
		tools = append(tools, packages...)
	}
	sort.Slice(tools, func(i, j int) bool {
		return tools[i].Name+"@"+tools[i].Version < tools[j].Name+"@"+tools[j].Version
	})
	if len(tools) == 0 {
		return nil, errors.New("no scanner runtime packages were installed by Qlty")
	}
	return tools, nil
}

var qualityToolName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func installedQualityPackages(root, toolName string) ([]model.QualityToolIdentity, error) {
	if !qualityToolName.MatchString(toolName) {
		return nil, fmt.Errorf("invalid installed Qlty tool name %q", toolName)
	}
	toolRoot := filepath.Join(root, toolName)
	packages, err := os.ReadDir(toolRoot)
	if err != nil {
		return nil, err
	}
	var tools []model.QualityToolIdentity
	for _, pkg := range packages {
		if !pkg.IsDir() || strings.HasSuffix(pkg.Name(), qualityInstallationDebugSuffix) {
			continue
		}
		identity, err := installedQualityPackage(toolRoot, toolName, pkg.Name())
		if err != nil {
			return nil, err
		}
		tools = append(tools, identity)
	}
	return tools, nil
}

func installedQualityPackage(toolRoot, toolName, name string) (model.QualityToolIdentity, error) {
	var identity model.QualityToolIdentity
	match := qualityPackageDirectory.FindStringSubmatch(name)
	if match == nil || strings.TrimSpace(match[1]) == "" {
		return identity, fmt.Errorf("unrecognized installed Qlty tool package %s/%s", toolName, name)
	}
	info, err := os.Lstat(filepath.Join(toolRoot, name+".done"))
	if err != nil || !info.Mode().IsRegular() {
		return identity, fmt.Errorf("missing completed-install marker for Qlty tool package %s/%s", toolName, name)
	}
	hasAssets, err := qualityPackageHasAssets(filepath.Join(toolRoot, name))
	if err != nil || !hasAssets {
		return identity, fmt.Errorf("no runtime assets in Qlty tool package %s/%s", toolName, name)
	}
	return model.QualityToolIdentity{Name: toolName, Version: match[1], Fingerprint: match[2]}, nil
}

func qualityPackageHasAssets(root string) (bool, error) {
	found := false
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root || entry.IsDir() {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			found = true
		}
		return nil
	})
	return found, err
}

func hashQualityTree(root string) (string, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("missing or unsafe Qlty scanner runtime directory")
	}
	rooted, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = rooted.Close() }()
	tree := qualityTreeHasher{root: rooted, digest: sha256.New()}
	if err := filepath.WalkDir(root, tree.recordEntry); err != nil {
		return "", err
	}
	return hex.EncodeToString(tree.digest.Sum(nil)), nil
}

type qualityTreeHasher struct {
	root   *os.Root
	digest hash.Hash
	bytes  int64
	count  int
}

func (tree *qualityTreeHasher) recordEntry(path string, entry os.DirEntry, walkErr error) error {
	root := tree.root.Name()
	if walkErr != nil || path == root {
		return walkErr
	}
	relative, err := filepath.Rel(root, path)
	if err != nil {
		return err
	}
	if entry.IsDir() && strings.HasSuffix(entry.Name(), qualityInstallationDebugSuffix) {
		return filepath.SkipDir
	}
	tree.count++
	if tree.count > qualityRuntimeFileLimit {
		return errors.New("file-count limit exceeded by Qlty scanner runtime")
	}
	return tree.recordPath(relative)
}

func (tree *qualityTreeHasher) recordPath(relative string) error {
	path := filepath.ToSlash(relative)
	writeQualityRecordField(tree.digest, []byte(path))
	info, err := tree.root.Lstat(path)
	if err != nil {
		return err
	}
	var mode [4]byte
	binary.BigEndian.PutUint32(mode[:], uint32(info.Mode().Perm()&^0222))
	writeQualityRecordField(tree.digest, mode[:])
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return tree.recordLink(relative)
	case info.IsDir():
		writeQualityRecordField(tree.digest, []byte("directory"))
		return nil
	case info.Mode().IsRegular():
		return tree.recordFile(path)
	default:
		return errors.New("special file in Qlty scanner runtime")
	}
}

func (tree *qualityTreeHasher) recordLink(relative string) error {
	path := filepath.ToSlash(relative)
	target, err := tree.root.Readlink(path)
	if err != nil {
		return err
	}
	canonicalTarget, err := rootedQualityLinkTarget(tree.root, relative, target)
	if err != nil {
		return fmt.Errorf("unsafe symlink %s -> %q in Qlty scanner runtime: %w", path, target, err)
	}
	writeQualityRecordField(tree.digest, []byte("symlink"))
	writeQualityRecordField(tree.digest, []byte(filepath.ToSlash(canonicalTarget)))
	return nil
}

func (tree *qualityTreeHasher) recordFile(path string) error {
	writeQualityRecordField(tree.digest, []byte("file"))
	file, err := tree.root.Open(path)
	if err != nil {
		return err
	}
	fileHash := sha256.New()
	written, copyErr := io.Copy(fileHash, io.LimitReader(file, qualityRuntimeByteLimit-tree.bytes+1))
	closeErr := file.Close()
	tree.bytes += written
	if tree.bytes > qualityRuntimeByteLimit {
		return errors.New("byte limit exceeded by Qlty scanner runtime")
	}
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	var size [8]byte
	binary.BigEndian.PutUint64(size[:], uint64(written))
	writeQualityRecordField(tree.digest, size[:])
	writeQualityRecordField(tree.digest, fileHash.Sum(nil))
	return nil
}

func rootedQualityLinkTarget(root *os.Root, linkPath, target string) (string, error) {
	var rootedTarget string
	if filepath.IsAbs(target) {
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return "", err
		}
		rootName, err := filepath.EvalSymlinks(root.Name())
		if err != nil {
			return "", err
		}
		rootedTarget, err = filepath.Rel(rootName, resolved)
		if err != nil || !filepath.IsLocal(rootedTarget) {
			return "", errors.New("absolute symlink escapes runtime root")
		}
	} else {
		rootedTarget = filepath.Clean(filepath.Join(filepath.Dir(linkPath), target))
		if !filepath.IsLocal(rootedTarget) {
			return "", errors.New("relative symlink escapes runtime root")
		}
	}
	if _, err := root.Lstat(filepath.ToSlash(rootedTarget)); err != nil {
		return "", err
	}
	return rootedTarget, nil
}

func copyApprovedQualityTree(ctx context.Context, source, destination, expectedHash string) error {
	if err := validateQualityCopyPaths(source, destination, expectedHash); err != nil {
		return err
	}
	sourceRoot, err := os.OpenRoot(source)
	if err != nil {
		return err
	}
	defer func() { _ = sourceRoot.Close() }()
	copier := qualityTreeCopier{source: sourceRoot, destination: destination}
	if err := copier.materialize(ctx); err != nil {
		return err
	}
	return verifyQualityTreeCopy(source, destination, expectedHash)
}

func validateQualityCopyPaths(source, destination, expectedHash string) error {
	if !filepath.IsAbs(source) || !filepath.IsAbs(destination) || qualityPathsOverlap(source, destination) {
		return errors.New("approved Qlty runtime paths must be distinct absolute paths")
	}
	before, err := hashQualityTree(source)
	if err != nil || before != expectedHash {
		return errors.New("approved Qlty scanner runtime changed before copy")
	}
	if _, err := os.Lstat(destination); err == nil {
		return errors.New("candidate Qlty scanner runtime destination already exists")
	} else if !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Qlty opens existing installer locks read/write before consulting the
// completed-install marker. Copy no new paths and keep the locks in the tree
// hash. Seatbelt separately limits these exact leaves to data writes.
func prepareQltyToolLocks(root string) ([]string, error) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return nil, errors.New("Qlty tools cache must be a real directory")
	}
	tools, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var locks []string
	for _, tool := range tools {
		if !tool.IsDir() || !qualityToolName.MatchString(tool.Name()) {
			continue
		}
		paths, err := os.ReadDir(filepath.Join(root, tool.Name()))
		if err != nil {
			return nil, err
		}
		for _, path := range paths {
			name, isLock := strings.CutSuffix(path.Name(), ".lock")
			if !isLock || !qualityPackageDirectory.MatchString(name) || !path.Type().IsRegular() {
				continue
			}
			info, err := path.Info()
			if err != nil {
				return nil, err
			}
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok || stat.Nlink != 1 || info.Size() != 0 || info.Mode().Perm()&0111 != 0 {
				return nil, errors.New("invalid transient Qlty installer lock")
			}
			relative := filepath.Join(tool.Name(), path.Name())
			if err := os.Chmod(filepath.Join(root, relative), info.Mode().Perm()|0200); err != nil {
				return nil, err
			}
			locks = append(locks, relative)
		}
	}
	return locks, nil
}

func verifyQualityTreeCopy(source, destination, expectedHash string) error {
	after, err := hashQualityTree(source)
	if err != nil || after != expectedHash {
		return errors.New("approved Qlty scanner runtime changed during copy")
	}
	copied, err := hashQualityTree(destination)
	if err != nil || copied != expectedHash {
		return errors.New("copied Qlty scanner runtime failed identity verification")
	}
	return nil
}

type qualityCopyDirectory struct {
	path string
	mode os.FileMode
}

type qualityTreeCopier struct {
	source      *os.Root
	destination string
	bytes       int64
	count       int
	directories []qualityCopyDirectory
}

func (copier *qualityTreeCopier) materialize(ctx context.Context) error {
	if err := os.MkdirAll(copier.destination, 0700); err != nil {
		return err
	}
	err := filepath.WalkDir(copier.source.Name(), func(path string, _ os.DirEntry, walkErr error) error {
		return copier.copyEntry(ctx, path, walkErr)
	})
	if err != nil {
		return err
	}
	// Seal directories from the leaves upward after their contents exist.
	for index := len(copier.directories) - 1; index >= 0; index-- {
		dir := copier.directories[index]
		if err := os.Chmod(dir.path, dir.mode&^0222); err != nil {
			return err
		}
	}
	return os.Chmod(copier.destination, 0500)
}

func (copier *qualityTreeCopier) copyEntry(ctx context.Context, path string, walkErr error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	root := copier.source.Name()
	if walkErr != nil || path == root {
		return walkErr
	}
	relative, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(relative) {
		return errors.New("unsafe scanner runtime path")
	}
	copier.count++
	if copier.count > qualityRuntimeFileLimit {
		return errors.New("approved scanner runtime exceeds file-count limit")
	}
	return copier.copyPath(ctx, relative)
}

func (copier *qualityTreeCopier) copyPath(ctx context.Context, relative string) error {
	info, err := copier.source.Lstat(filepath.ToSlash(relative))
	if err != nil {
		return err
	}
	target := filepath.Join(copier.destination, relative)
	switch {
	case info.IsDir():
		return copier.createDirectory(target, info.Mode().Perm())
	case info.Mode()&os.ModeSymlink != 0:
		return copier.copyLink(relative, target)
	case info.Mode().IsRegular():
		return copier.copyFile(ctx, relative, target, info.Mode().Perm())
	default:
		return errors.New("special file in Qlty scanner runtime")
	}
}

func (copier *qualityTreeCopier) createDirectory(target string, mode os.FileMode) error {
	if err := os.Mkdir(target, 0700); err != nil {
		return err
	}
	copier.directories = append(copier.directories, qualityCopyDirectory{path: target, mode: mode})
	return nil
}

func (copier *qualityTreeCopier) copyLink(relative, destination string) error {
	target, err := copier.source.Readlink(filepath.ToSlash(relative))
	if err != nil {
		return err
	}
	canonical, err := rootedQualityLinkTarget(copier.source, relative, target)
	if err != nil {
		return err
	}
	link, err := filepath.Rel(filepath.Dir(destination), filepath.Join(copier.destination, canonical))
	if err != nil {
		return err
	}
	return os.Symlink(link, destination)
}

func (copier *qualityTreeCopier) copyFile(ctx context.Context, relative, destination string, mode os.FileMode) error {
	input, err := copier.source.Open(filepath.ToSlash(relative))
	if err != nil {
		return err
	}
	output, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode&^0222)
	if err != nil {
		_ = input.Close()
		return err
	}
	reader := contextReader{ctx: ctx, reader: input}
	written, copyErr := io.Copy(output, io.LimitReader(reader, qualityRuntimeByteLimit-copier.bytes+1))
	copier.bytes += written
	if copier.bytes > qualityRuntimeByteLimit {
		copyErr = errors.Join(copyErr, errors.New("approved scanner runtime exceeds byte limit"))
	}
	// The scanner identity includes mode bits. A restrictive launcher umask
	// must not change them inside the private staging directory.
	return errors.Join(copyErr, output.Chmod(mode&^0222), input.Close(), output.Close())
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader contextReader) Read(data []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	return reader.reader.Read(data)
}

func writeQualityRecordField(dst io.Writer, field []byte) {
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(field)))
	_, _ = dst.Write(length[:])
	_, _ = dst.Write(field)
}

func hashRegularFile(path string, limit int64) (string, int64, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return "", 0, errors.New("file is missing, not regular, or exceeds hash limit")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	count, copyErr := io.Copy(hash, io.LimitReader(file, limit+1))
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return "", 0, err
	}
	if count > limit {
		return "", 0, errors.New("file exceeds hash limit")
	}
	return hex.EncodeToString(hash.Sum(nil)), count, nil
}
