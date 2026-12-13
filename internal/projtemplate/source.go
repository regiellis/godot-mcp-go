package projtemplate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SourceKind is where an addon (or a template) comes from.
type SourceKind int

const (
	SourcePath   SourceKind = iota // path:<dir>, relative to the template folder
	SourceGitHub                   // github:owner/repo@ref//subdir
	SourceGit                      // git+<url>@ref//subdir
	SourceURL                      // https://host/file.zip//subdir
)

// Source is a parsed source string.
type Source struct {
	Kind   SourceKind
	Raw    string
	Path   string // SourcePath
	Owner  string // SourceGitHub
	Repo   string // SourceGitHub
	URL    string // SourceGit, SourceURL
	Ref    string // SourceGitHub, SourceGit: the pinned tag, branch or commit
	Subdir string // inside the repository or archive
}

const sourceForms = `path:<dir>, github:owner/repo@<tag or commit>//<subdir>, git+<url>@<tag or commit>//<subdir>, or https://<host>/<file>.zip//<subdir>`

var ghRe = regexp.MustCompile(`^([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)$`)

// ParseSource reads one of the four source forms. A GitHub or git source must
// name a ref: an unpinned addon would install whatever the branch holds that
// day, and the lock file could not say what a second create should fetch.
func ParseSource(s string) (Source, error) {
	src := Source{Raw: s}
	switch {
	case strings.HasPrefix(s, "path:"):
		src.Kind, src.Path = SourcePath, strings.TrimPrefix(s, "path:")
		if src.Path == "" {
			return src, fmt.Errorf("path: needs a directory")
		}
	case strings.HasPrefix(s, "github:"):
		src.Kind = SourceGitHub
		rest, sub, _ := strings.Cut(strings.TrimPrefix(s, "github:"), "//")
		src.Subdir = sub
		repo, ref, ok := strings.Cut(rest, "@")
		if !ok || ref == "" {
			return src, fmt.Errorf("pin a tag or commit, as in github:%s@v1.0.0", repo)
		}
		m := ghRe.FindStringSubmatch(repo)
		if m == nil {
			return src, fmt.Errorf("%q is not owner/repo", repo)
		}
		src.Owner, src.Repo, src.Ref = m[1], m[2], ref
	case strings.HasPrefix(s, "git+"):
		src.Kind = SourceGit
		url, sub := splitSubdir(strings.TrimPrefix(s, "git+"))
		src.Subdir = sub
		at, slash := strings.LastIndex(url, "@"), strings.LastIndex(url, "/")
		if at < 0 || at < slash || at == len(url)-1 {
			return src, fmt.Errorf("pin a tag or commit, as in git+%s@v1.0.0", url)
		}
		src.URL, src.Ref = url[:at], url[at+1:]
	case strings.HasPrefix(s, "https://"), strings.HasPrefix(s, "http://"):
		src.Kind = SourceURL
		src.URL, src.Subdir = splitSubdir(s)
	default:
		return src, fmt.Errorf("unknown source %q; use %s", s, sourceForms)
	}
	if src.Subdir != "" {
		if err := relPath(src.Subdir); err != nil {
			return src, fmt.Errorf("subdir: %v", err)
		}
	}
	return src, nil
}

// splitSubdir separates a trailing //subdir from a URL, past its scheme's own //.
func splitSubdir(u string) (string, string) {
	start := 0
	if i := strings.Index(u, "://"); i >= 0 {
		start = i + 3
	}
	if i := strings.Index(u[start:], "//"); i >= 0 {
		return u[:start+i], u[start+i+2:]
	}
	return u, ""
}

// DefaultName is the addons/ folder name when the template gives none: the last
// part of the subdir, else the repository or file name.
func (s Source) DefaultName() string {
	if s.Subdir != "" {
		return path.Base(s.Subdir)
	}
	switch s.Kind {
	case SourcePath:
		return filepath.Base(filepath.Clean(s.Path))
	case SourceGitHub:
		return s.Repo
	}
	base := path.Base(strings.TrimRight(s.URL, "/"))
	return strings.TrimSuffix(strings.TrimSuffix(base, ".git"), ".zip")
}

// Fetcher gets sources onto disk. Its endpoints are fields so tests can point
// them at a local server.
type Fetcher struct {
	HTTP       *http.Client
	GitHubAPI  string // https://api.github.com
	GitHubZip  string // https://codeload.github.com
	Token      string // sent to GitHub when set (GITHUB_TOKEN or GH_TOKEN)
	Git        string // the git executable
	Work       string // a scratch folder the fetched trees are unpacked into
	downloaded int
}

// Fetched is a source on disk, with what the lock file records about it.
type Fetched struct {
	Dir           string
	Commit        string
	ArchiveSHA256 string
}

// NewFetcher returns a Fetcher for the real endpoints.
func NewFetcher(work string) *Fetcher {
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		token = os.Getenv("GH_TOKEN")
	}
	return &Fetcher{HTTP: http.DefaultClient, GitHubAPI: "https://api.github.com", GitHubZip: "https://codeload.github.com", Token: token, Git: "git", Work: work}
}

// Fetch brings a source onto disk. base resolves a relative path: source.
func (f *Fetcher) Fetch(ctx context.Context, src Source, base, wantSHA256 string) (Fetched, error) {
	var out Fetched
	var root string
	switch src.Kind {
	case SourcePath:
		p := src.Path
		if !filepath.IsAbs(p) {
			p = filepath.Join(base, p)
		}
		out.Dir = p
	case SourceGitHub:
		commit, err := f.githubCommit(ctx, src)
		if err != nil {
			return out, err
		}
		data, err := f.get(ctx, fmt.Sprintf("%s/%s/%s/zip/%s", f.GitHubZip, src.Owner, src.Repo, commit), true)
		if err != nil {
			return out, err
		}
		out.Commit, out.ArchiveSHA256 = commit, sum(data)
		if root, err = f.unzip(data); err != nil {
			return out, err
		}
		root = soleChild(root) // GitHub archives wrap everything in repo-<sha>/
		out.Dir = filepath.Join(root, filepath.FromSlash(src.Subdir))
	case SourceGit:
		dir, commit, err := f.gitCheckout(ctx, src)
		if err != nil {
			return out, err
		}
		out.Commit, out.Dir = commit, filepath.Join(dir, filepath.FromSlash(src.Subdir))
	case SourceURL:
		data, err := f.get(ctx, src.URL, false)
		if err != nil {
			return out, err
		}
		out.ArchiveSHA256 = sum(data)
		if wantSHA256 != "" && !strings.EqualFold(wantSHA256, out.ArchiveSHA256) {
			return out, fmt.Errorf("%s: sha256 is %s, the template expects %s", src.URL, out.ArchiveSHA256, wantSHA256)
		}
		if root, err = f.unzip(data); err != nil {
			return out, err
		}
		if src.Subdir == "" {
			root = soleChild(root)
		}
		out.Dir = filepath.Join(root, filepath.FromSlash(src.Subdir))
	}
	if fi, err := os.Stat(out.Dir); err != nil || !fi.IsDir() {
		return out, fmt.Errorf("%s: %s is not a folder in that source", src.Raw, displaySub(src))
	}
	return out, nil
}

func displaySub(s Source) string {
	if s.Subdir == "" {
		return "the root"
	}
	return s.Subdir
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (f *Fetcher) githubCommit(ctx context.Context, src Source) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/repos/%s/%s/commits/%s", f.GitHubAPI, src.Owner, src.Repo, src.Ref), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github.sha")
	if f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("github:%s/%s: %w", src.Owner, src.Repo, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
		return "", fmt.Errorf("github:%s/%s has no ref %q (or the repository is private; set GITHUB_TOKEN)", src.Owner, src.Repo, src.Ref)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("github:%s/%s: resolving %q: HTTP %d", src.Owner, src.Repo, src.Ref, resp.StatusCode)
	}
	commit := strings.TrimSpace(string(body))
	if !shaRe.MatchString(commit) {
		return "", fmt.Errorf("github:%s/%s: unexpected answer resolving %q", src.Owner, src.Repo, src.Ref)
	}
	return commit, nil
}

// maxArchive bounds one download and maxUnpacked one archive's contents, so a
// wrong URL cannot fill the disk.
const (
	maxArchive  = 512 << 20
	maxUnpacked = 2 << 30
	maxEntries  = 200000
)

func (f *Fetcher) get(ctx context.Context, url string, github bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if github && f.Token != "" {
		req.Header.Set("Authorization", "Bearer "+f.Token)
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxArchive+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	if len(data) > maxArchive {
		return nil, fmt.Errorf("%s: larger than %d MB", url, maxArchive>>20)
	}
	return data, nil
}

// unzip extracts into a fresh folder under Work and returns it. An entry naming
// a path outside that folder is refused, not skipped: an archive built to escape
// is not one to install from.
func (f *Fetcher) unzip(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("not a zip archive: %w", err)
	}
	if len(zr.File) > maxEntries {
		return "", fmt.Errorf("archive holds %d entries, more than %d", len(zr.File), maxEntries)
	}
	f.downloaded++
	dest := filepath.Join(f.Work, fmt.Sprintf("src-%d", f.downloaded))
	var total uint64
	for _, zf := range zr.File {
		name := path.Clean(strings.ReplaceAll(zf.Name, `\`, "/"))
		if err := relPath(name); err != nil && name != "." {
			return "", fmt.Errorf("archive entry %q points outside the archive", zf.Name)
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if zf.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
			continue
		}
		if !zf.Mode().IsRegular() {
			continue // links and devices have no place in an addon
		}
		total += zf.UncompressedSize64
		if total > maxUnpacked {
			return "", fmt.Errorf("archive unpacks to more than %d MB", maxUnpacked>>20)
		}
		if err := writeZipFile(zf, target); err != nil {
			return "", err
		}
	}
	return dest, nil
}

func writeZipFile(zf *zip.File, target string) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	rc, err := zf.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	out, err := os.Create(target)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(rc, int64(zf.UncompressedSize64)+1)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// soleChild descends into a folder's only entry when that entry is a folder,
// the wrapper most archives carry.
func soleChild(dir string) string {
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 1 && entries[0].IsDir() {
		return filepath.Join(dir, entries[0].Name())
	}
	return dir
}

func (f *Fetcher) gitCheckout(ctx context.Context, src Source) (string, string, error) {
	f.downloaded++
	dir := filepath.Join(f.Work, fmt.Sprintf("src-%d", f.downloaded))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, f.Git, append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := run("init", "-q"); err != nil {
		return "", "", err
	}
	// A shallow fetch of the ref works for tags and branches, and for a commit on
	// servers that allow it; otherwise fetch everything and check the ref out.
	target := "FETCH_HEAD"
	if _, err := run("fetch", "-q", "--depth", "1", src.URL, src.Ref); err != nil {
		if _, err := run("fetch", "-q", "--tags", src.URL); err != nil {
			return "", "", fmt.Errorf("%s: %w", src.Raw, err)
		}
		target = src.Ref
	}
	if _, err := run("checkout", "-q", target); err != nil {
		return "", "", fmt.Errorf("%s: ref %q: %w", src.Raw, src.Ref, err)
	}
	commit, err := run("rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	return dir, commit, nil
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// CopyTree copies src into dst, leaving out .git folders. dst must not exist.
func CopyTree(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return fmt.Errorf("%s already exists", dst)
	}
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}

// TreeSHA256 hashes a folder by its sorted relative paths and file contents, so
// the same addon tree hashes the same wherever it was fetched from.
func TreeSHA256(dir string) (string, error) {
	var files []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			rel, _ := filepath.Rel(dir, p)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(files)
	h := sha256.New()
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\n%s\n", rel, sum(data))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ErrNoPluginCfg is returned when an addon marked enable has no plugin.cfg.
var ErrNoPluginCfg = errors.New("has no plugin.cfg, so it cannot be enabled")
