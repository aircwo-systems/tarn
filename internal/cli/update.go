package cli

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/aircwo-systems/tarn/internal/config"
	"github.com/spf13/cobra"
)

const (
	maxUpdateArchiveBytes = 512 << 20
	updateCheckCacheTTL   = 24 * time.Hour
	updateCheckCacheName  = "update-check.json"
	updateCheckSubdirName = "cli"
)

var (
	updateDownloadBaseURL       = "https://github.com/aircwo-systems/tarn/releases/download"
	updateHTTPClient            = &http.Client{Timeout: 5 * time.Minute}
	updateExecutablePath        = os.Executable
	updateGOOS                  = runtime.GOOS
	updateGOARCH                = runtime.GOARCH
	updateCheckNow              = time.Now
	updateCheckHTTPClient       = &http.Client{Timeout: 2 * time.Second}
	updateCheckLatestReleaseURL = "https://api.github.com/repos/aircwo-systems/tarn/releases/latest"
	updateCheckReleasesURL      = "https://api.github.com/repos/aircwo-systems/tarn/releases?per_page=20"
	updateSmokeTest             = func(path string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, "--help")
		cmd.Env = append(os.Environ(), "TARN_DISABLE_UPDATE_CHECK=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
)

type (
	updateOptions struct {
		CurrentVersion, TargetVersion, DataDir string
		CheckOnly, Force                       bool
	}
	updateCheckOptions struct {
		CurrentVersion, DataDir string
		Force                   bool
	}
	updateCheckResult struct {
		CurrentVersion, LatestVersion, ReleaseURL string
		Outdated, FromCache                       bool
		CheckedAt                                 time.Time
	}
	updateCheckCache struct {
		CurrentVersion string    `json:"currentVersion"`
		LatestVersion  string    `json:"latestVersion"`
		ReleaseURL     string    `json:"releaseUrl"`
		CheckedAt      time.Time `json:"checkedAt"`
	}
	latestReleaseResponse struct {
		TagName    string `json:"tag_name"`
		HTMLURL    string `json:"html_url"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	semanticVersion struct {
		Major, Minor, Patch int
		Prerelease          string
	}
)

func newUpdateCmd() *cobra.Command {
	var target string
	var checkOnly, force bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update tarn to the latest release",
		Long: `Download the latest tarn release (or --version), verify it against the
release checksums.txt, and replace the running binary in place.

Only binaries installed by the tarn install script (~/.tarn/bin, or
TARN_INSTALL_DIR) are updated; use your package manager or rebuild otherwise.`,
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runUpdate(cmd.Context(), cmd.OutOrStdout(), updateOptions{
				CurrentVersion: version, TargetVersion: target, DataDir: resolveCLIDataDir(cmd),
				CheckOnly: checkOnly, Force: force,
			})
		},
	}
	cmd.Flags().StringVar(&target, "version", "", "Install a specific release tag (e.g. v0.4.0) instead of the latest")
	cmd.Flags().BoolVar(&checkOnly, "check", false, "Report what would be installed without changing anything")
	cmd.Flags().BoolVar(&force, "force", false, "Update dev builds and binaries outside the install directory")
	return cmd
}

func runUpdate(ctx context.Context, out io.Writer, opts updateOptions) error {
	exe, err := updateExecutablePath()
	if err != nil {
		return fmt.Errorf("locate tarn binary: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if !opts.Force {
		if err := checkManagedInstall(exe); err != nil {
			return err
		}
		if _, ok := parseSemanticVersion(opts.CurrentVersion); !ok || strings.HasSuffix(opts.CurrentVersion, "-dev") {
			return fmt.Errorf("tarn %s is a development build; rebuild from source or pass --force", opts.CurrentVersion)
		}
	}

	tag := strings.TrimSpace(opts.TargetVersion)
	if tag == "" {
		lookupCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		release, err := fetchLatestRelease(lookupCtx)
		if err != nil {
			return fmt.Errorf("look up latest release: %w", err)
		}
		if tag = strings.TrimSpace(release.TagName); tag == "" {
			return errors.New("no release information available")
		}
		if !opts.Force && !isOutdatedVersion(opts.CurrentVersion, tag) {
			_, _ = fmt.Fprintf(out, "tarn %s is up to date\n", opts.CurrentVersion)
			return nil
		}
	} else if !strings.HasPrefix(tag, "v") {
		tag = "v" + tag
	}

	asset, err := updateAssetName(updateGOOS, updateGOARCH)
	if err != nil {
		return err
	}
	if opts.CheckOnly {
		_, _ = fmt.Fprintf(out, "Would update tarn %s -> %s (%s)\n  %s\n", opts.CurrentVersion, tag, asset, exe)
		return nil
	}

	_, _ = fmt.Fprintf(out, "Updating tarn %s -> %s\n", opts.CurrentVersion, tag)
	base := strings.TrimRight(updateDownloadBaseURL, "/") + "/" + tag
	sums, err := downloadBytes(ctx, base+"/checksums.txt")
	if err != nil {
		return fmt.Errorf("download checksums.txt: %w (releases before checksums were published can't be verified; use the install script)", err)
	}
	expected, err := checksumFor(sums, asset)
	if err != nil {
		return err
	}
	archive, err := downloadBytes(ctx, base+"/"+asset)
	if err != nil {
		return fmt.Errorf("download %s: %w", asset, err)
	}
	actual := sha256.Sum256(archive)
	if hex.EncodeToString(actual[:]) != expected {
		return fmt.Errorf("checksum mismatch for %s (expected %s, got %s); not installing", asset, expected, hex.EncodeToString(actual[:]))
	}
	_, _ = fmt.Fprintln(out, "  checksum verified")

	binName := "tarn"
	if updateGOOS == "windows" {
		binName = "tarn.exe"
	}
	bin, err := extractBinary(archive, asset, binName)
	if err != nil {
		return err
	}
	if err := replaceExecutable(exe, bin); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(out, "  installed %s\n", exe)

	cfg := config.Default()
	if strings.TrimSpace(opts.DataDir) != "" {
		cfg.DataDir = opts.DataDir
	}
	if data, err := os.ReadFile(cfg.PIDFilePath()); err == nil {
		if pid := strings.TrimSpace(string(data)); pid != "" {
			_, _ = fmt.Fprintf(out, "A tarn server may be running (pid %s); restart it with `tarn stop && tarn start` to use %s.\n", pid, tag)
		}
	}
	_, _ = fmt.Fprintf(out, "tarn is now %s\n", tag)
	return nil
}

func checkManagedInstall(exe string) error {
	dir := filepath.Clean(filepath.Dir(exe))
	var dirs []string
	if v := strings.TrimSpace(os.Getenv("TARN_INSTALL_DIR")); v != "" {
		dirs = append(dirs, v)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".tarn", "bin"), filepath.Join(home, ".local", "bin"))
	}
	for _, allowed := range dirs {
		if resolved, err := filepath.EvalSymlinks(allowed); err == nil {
			allowed = resolved
		}
		if dir == filepath.Clean(allowed) {
			return nil
		}
	}

	hint := "reinstall with: curl -fsSL https://aircwo-systems.github.io/tarn/install.sh | sh"
	switch {
	case strings.Contains(dir, "/Cellar/") || strings.Contains(dir, "/homebrew/") || strings.Contains(dir, "/linuxbrew/"):
		hint = "this binary is managed by Homebrew; run: brew upgrade tarn"
	case strings.HasSuffix(dir, string(filepath.Separator)+"build"):
		hint = "this looks like a local build; run: git pull && make build"
	case isGoBinDir(dir):
		hint = "this binary was installed with go install; rerun go install"
	}
	return fmt.Errorf("tarn at %s was not installed by the tarn installer; %s (or pass --force)", exe, hint)
}

func isGoBinDir(dir string) bool {
	if v := os.Getenv("GOBIN"); v != "" && filepath.Clean(v) == dir {
		return true
	}
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		if home, err := os.UserHomeDir(); err == nil {
			gopath = filepath.Join(home, "go")
		}
	}
	return gopath != "" && filepath.Join(gopath, "bin") == dir
}

func updateAssetName(goos, goarch string) (string, error) {
	switch goos + "/" + goarch {
	case "darwin/arm64", "darwin/amd64", "linux/amd64", "linux/arm64":
		return fmt.Sprintf("tarn-%s-%s.tar.gz", goos, goarch), nil
	case "windows/amd64":
		return "tarn-windows-amd64.zip", nil
	}
	return "", fmt.Errorf("no prebuilt tarn release for %s/%s", goos, goarch)
}

func downloadBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tarn-cli-update")
	resp, err := updateHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxUpdateArchiveBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxUpdateArchiveBytes {
		return nil, fmt.Errorf("GET %s: response exceeds %d bytes", url, maxUpdateArchiveBytes)
	}
	return body, nil
}

func checksumFor(sums []byte, asset string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(sums))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			sum := strings.ToLower(fields[0])
			if _, err := hex.DecodeString(sum); err != nil || len(sum) != sha256.Size*2 {
				return "", fmt.Errorf("malformed checksum for %s", asset)
			}
			return sum, nil
		}
	}
	return "", fmt.Errorf("no checksum for %s in checksums.txt", asset)
}

func extractBinary(archive []byte, asset, binName string) ([]byte, error) {
	if strings.HasSuffix(asset, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", asset, err)
		}
		for _, f := range zr.File {
			if f.Name == binName {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, maxUpdateArchiveBytes))
			}
		}
		return nil, fmt.Errorf("%s not found in %s", binName, asset)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", asset, err)
	}
	defer gz.Close()
	for tr := tar.NewReader(gz); ; {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s not found in %s", binName, asset)
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", asset, err)
		}
		if hdr.Typeflag == tar.TypeReg && strings.TrimPrefix(hdr.Name, "./") == binName {
			return io.ReadAll(io.LimitReader(tr, maxUpdateArchiveBytes))
		}
	}
}

func replaceExecutable(exe string, bin []byte) error {
	dir := filepath.Dir(exe)
	tmp, err := os.CreateTemp(dir, ".tarn-update-*")
	if err != nil {
		return fmt.Errorf("stage update in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := tmp.Write(bin); err != nil {
		tmp.Close()
		return fmt.Errorf("stage update: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("stage update: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("stage update: %w", err)
	}

	backup := exe + ".old"
	_ = os.Remove(backup)
	if err := os.Rename(exe, backup); err != nil {
		return fmt.Errorf("replace %s: %w", exe, err)
	}
	if err := os.Rename(tmpPath, exe); err != nil {
		_ = os.Rename(backup, exe)
		return fmt.Errorf("replace %s: %w", exe, err)
	}
	if err := updateSmokeTest(exe); err != nil {
		_ = os.Remove(exe)
		if rbErr := os.Rename(backup, exe); rbErr != nil {
			return fmt.Errorf("new binary failed to run (%v) and rollback failed: %w; previous binary is at %s", err, rbErr, backup)
		}
		return fmt.Errorf("new binary failed to run, kept previous version: %w", err)
	}
	_ = os.Remove(backup)
	return nil
}

func maybePrintUpdateNotice(out io.Writer, dataDir, currentVersion string) {
	if shouldDisableUpdateCheck() {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		if res, err := checkForUpdates(ctx, updateCheckOptions{CurrentVersion: currentVersion, DataDir: dataDir}); err == nil && res.Outdated {
			_, _ = fmt.Fprintf(out, "Update available: tarn %s -> %s (run `tarn update`)\n", res.CurrentVersion, res.LatestVersion)
		}
	}()
}

func runVersionUpdateCheck(cmd *cobra.Command, out io.Writer, currentVersion string) error {
	ctx, cancel := context.WithTimeout(cmd.Context(), 3*time.Second)
	defer cancel()
	res, err := checkForUpdates(ctx, updateCheckOptions{CurrentVersion: currentVersion, DataDir: resolveCLIDataDir(cmd), Force: true})
	if err != nil {
		return fmt.Errorf("failed to check for updates: %w", err)
	}
	if res.Outdated {
		_, _ = fmt.Fprintf(out, "Update available: tarn %s -> %s\n", res.CurrentVersion, res.LatestVersion)
		if strings.TrimSpace(res.ReleaseURL) != "" {
			_, _ = fmt.Fprintf(out, "Release notes: %s\n", res.ReleaseURL)
		}
		_, _ = fmt.Fprintln(out, "Run `tarn update` to install it.")
		return nil
	}
	if strings.TrimSpace(res.LatestVersion) == "" {
		_, _ = fmt.Fprintln(out, "No release information available.")
		return nil
	}
	_, _ = fmt.Fprintf(out, "tarn %s is up to date\n", res.CurrentVersion)
	return nil
}

func checkForUpdates(ctx context.Context, opts updateCheckOptions) (updateCheckResult, error) {
	res := updateCheckResult{CurrentVersion: strings.TrimSpace(opts.CurrentVersion)}
	if shouldDisableUpdateCheck() {
		return res, nil
	}
	dataDir := strings.TrimSpace(opts.DataDir)
	if dataDir == "" {
		dataDir = config.Default().DataDir
	}
	cachePath := filepath.Join(dataDir, updateCheckSubdirName, updateCheckCacheName)
	cached, hasCached, err := loadUpdateCheckCache(cachePath)
	if err != nil {
		return res, err
	}
	if hasCached && strings.EqualFold(cached.CurrentVersion, res.CurrentVersion) {
		res.LatestVersion, res.ReleaseURL, res.CheckedAt, res.FromCache = cached.LatestVersion, cached.ReleaseURL, cached.CheckedAt, true
		res.Outdated = isOutdatedVersion(res.CurrentVersion, cached.LatestVersion)
		if !opts.Force && updateCheckNow().Sub(cached.CheckedAt) < updateCheckCacheTTL {
			return res, nil
		}
	}
	release, err := fetchLatestRelease(ctx)
	if err != nil {
		if hasCached {
			return res, nil
		}
		return res, err
	}
	res.LatestVersion, res.ReleaseURL = strings.TrimSpace(release.TagName), strings.TrimSpace(release.HTMLURL)
	res.Outdated, res.CheckedAt, res.FromCache = isOutdatedVersion(res.CurrentVersion, res.LatestVersion), updateCheckNow().UTC(), false
	_ = saveUpdateCheckCache(cachePath, updateCheckCache{
		CurrentVersion: res.CurrentVersion, LatestVersion: res.LatestVersion, ReleaseURL: res.ReleaseURL, CheckedAt: res.CheckedAt,
	})
	return res, nil
}

func fetchLatestRelease(ctx context.Context) (*latestReleaseResponse, error) {
	if releases, err := fetchGitHubJSON[[]latestReleaseResponse](ctx, updateCheckReleasesURL, "releases"); err == nil {
		if best, ok := newestComparableRelease(releases); ok {
			return &best, nil
		}
	}
	rel, err := fetchGitHubJSON[latestReleaseResponse](ctx, updateCheckLatestReleaseURL, "release")
	if err != nil {
		return nil, err
	}
	return &rel, nil
}

func fetchGitHubJSON[T any](ctx context.Context, url, label string) (T, error) {
	var zero T
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return zero, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "tarn-cli-version-check")
	resp, err := updateCheckHTTPClient.Do(req)
	if err != nil {
		return zero, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return zero, fmt.Errorf("%s lookup failed (%d): %s", label, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		return zero, fmt.Errorf("parse %s response: %w", label, err)
	}
	return out, nil
}

func newestComparableRelease(releases []latestReleaseResponse) (latestReleaseResponse, bool) {
	var bestStable, bestAny latestReleaseResponse
	stableSet, anySet := false, false
	for _, r := range releases {
		sv, ok := parseSemanticVersion(r.TagName)
		if r.Draft || !ok {
			continue
		}
		if !anySet || isOutdatedVersion(bestAny.TagName, r.TagName) {
			bestAny, anySet = r, true
		}
		if sv.Prerelease == "" && (!stableSet || isOutdatedVersion(bestStable.TagName, r.TagName)) {
			bestStable, stableSet = r, true
		}
	}
	if stableSet && anySet {
		if c, ok := compareSemanticVersions(bestStable.TagName, bestAny.TagName); ok && c >= 0 {
			return bestStable, true
		}
		return bestAny, true
	}
	if stableSet {
		return bestStable, true
	}
	return bestAny, anySet
}

func loadUpdateCheckCache(path string) (updateCheckCache, bool, error) {
	var cached updateCheckCache
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return cached, false, nil
		}
		return cached, false, fmt.Errorf("read update-check cache: %w", err)
	}
	if err := json.Unmarshal(raw, &cached); err != nil {
		return cached, false, fmt.Errorf("decode update-check cache: %w", err)
	}
	return cached, true, nil
}

func saveUpdateCheckCache(path string, cached updateCheckCache) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create update-check cache dir: %w", err)
	}
	payload, err := json.Marshal(cached)
	if err != nil {
		return fmt.Errorf("encode update-check cache: %w", err)
	}
	return os.WriteFile(path, payload, 0o600)
}

func resolveCLIDataDir(cmd *cobra.Command) string {
	cfg := config.Default()
	cfg.LoadFromEnv()
	if cmd != nil {
		if v, err := cmd.Flags().GetString("data-dir"); err == nil && strings.TrimSpace(v) != "" {
			cfg.DataDir = strings.TrimSpace(v)
		}
	}
	return cfg.DataDir
}

func shouldDisableUpdateCheck() bool {
	b, err := strconv.ParseBool(strings.TrimSpace(os.Getenv("TARN_DISABLE_UPDATE_CHECK")))
	return err == nil && b
}

func isOutdatedVersion(current, latest string) bool {
	c, ok := compareSemanticVersions(current, latest)
	return ok && c < 0
}

func compareSemanticVersions(current, latest string) (int, bool) {
	a, ok1 := parseSemanticVersion(current)
	b, ok2 := parseSemanticVersion(latest)
	if !ok1 || !ok2 {
		return 0, false
	}
	if c := cmp.Or(cmp.Compare(a.Major, b.Major), cmp.Compare(a.Minor, b.Minor), cmp.Compare(a.Patch, b.Patch)); c != 0 {
		return c, true
	}
	if a.Prerelease == b.Prerelease {
		return 0, true
	}
	if a.Prerelease == "" {
		return 1, true
	}
	if b.Prerelease == "" {
		return -1, true
	}
	return comparePrereleaseIdentifiers(a.Prerelease, b.Prerelease), true
}

func comparePrereleaseIdentifiers(a, b string) int {
	ap, bp := strings.Split(a, "."), strings.Split(b, ".")
	for i := range min(len(ap), len(bp)) {
		an, aErr := strconv.Atoi(ap[i])
		bn, bErr := strconv.Atoi(bp[i])
		switch {
		case aErr == nil && bErr == nil:
			if c := cmp.Compare(an, bn); c != 0 {
				return c
			}
		case aErr == nil:
			return -1
		case bErr == nil:
			return 1
		default:
			if c := cmp.Compare(ap[i], bp[i]); c != 0 {
				return c
			}
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

func parseSemanticVersion(v string) (semanticVersion, bool) {
	norm := strings.TrimPrefix(strings.TrimSpace(v), "v")
	if norm == "" {
		return semanticVersion{}, false
	}
	norm, _, _ = strings.Cut(norm, "+")
	norm, pre, _ := strings.Cut(norm, "-")
	parts := strings.Split(norm, ".")
	if len(parts) != 3 {
		return semanticVersion{}, false
	}
	maj, e1 := strconv.Atoi(parts[0])
	minV, e2 := strconv.Atoi(parts[1])
	pat, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil {
		return semanticVersion{}, false
	}
	return semanticVersion{Major: maj, Minor: minV, Patch: pat, Prerelease: pre}, true
}
