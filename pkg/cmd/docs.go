package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/serpapi/serpapi-cli/pkg/api"
	clierrors "github.com/serpapi/serpapi-cli/pkg/errors"
	"github.com/serpapi/serpapi-cli/pkg/output"
)

const docsCacheTTL = 24 * time.Hour

var (
	docsSearchFlag  string
	docsRefreshFlag bool

	// reDocsEntry matches SerpApi's llms.txt Markdown list items:
	// - [Google Flights API](https://serpapi.com/google-flights-api.md): Description
	reDocsEntry = regexp.MustCompile(`^-\s+\[([^\]]+)\]\((https?://[^/]+/([^/()]+)\.md)\):\s*(.*)$`)
)

// docEntry is one API entry parsed from SerpApi's live /llms.txt catalog.
type docEntry struct {
	Title       string `json:"title"`
	Slug        string `json:"slug"`
	URL         string `json:"url"`
	Description string `json:"description"`
}

var docsCmd = &cobra.Command{
	Use:     "docs [ENGINE]",
	Aliases: []string{"engines"},
	Short:   "Discover engines and read live API docs (free, no key)",
	Long: `Browse SerpApi's live API catalog from https://serpapi.com/llms.txt and read
any engine's Markdown documentation directly in the terminal. Free, and needs
no API key.

Because the catalog is fetched from SerpApi directly (cached locally for 24h;
pass --refresh to bypass), new engines and parameters appear automatically
without updating the CLI.

With no argument, prints the catalog as a JSON array (filter with --search
or --jq). Catalog entries carry doc slugs, which can differ from the engine=
parameter; read the authoritative engine: line in the YAML front matter of
'serpapi docs <slug>'. With an ENGINE name or doc slug (such as google_flights,
extract, amazon, or google-flights-api), prints that engine's live Markdown
documentation including parameters, example request, and response shape.`,
	Example: `  serpapi docs --search flights
  serpapi docs --jq '.[].slug'
  serpapi docs google_flights
  serpapi docs extract
  serpapi docs --refresh --search tiktok`,
	Args: cobra.MaximumNArgs(1),
	RunE: runDocs,
}

func init() {
	docsCmd.Flags().StringVarP(&docsSearchFlag, "search", "s", "", "filter the API catalog by keyword (title, slug, or description)")
	docsCmd.Flags().BoolVar(&docsRefreshFlag, "refresh", false, "bypass the 24h local catalog cache and fetch fresh from serpapi.com")
	rootCmd.AddCommand(docsCmd)
}

func runDocs(cmd *cobra.Command, args []string) error {
	if len(args) == 1 && docsSearchFlag != "" {
		return &clierrors.UsageError{Message: "Use either 'serpapi docs <engine>' or 'serpapi docs --search <term>', not both"}
	}
	if len(args) == 1 && jqFlag != "" {
		return &clierrors.UsageError{Message: "--jq needs JSON, but 'serpapi docs <engine>' returns Markdown; use --jq with 'serpapi docs' or 'serpapi docs --search'"}
	}

	client := newClient("")
	ctx := cmd.Context()

	entries, err := loadDocsEntries(ctx, client, docsRefreshFlag)
	if err != nil {
		return err
	}

	if len(args) == 0 {
		if docsSearchFlag != "" {
			entries = filterDocs(entries, docsSearchFlag)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(entries); err != nil {
			return err
		}
		return handleOutput(cmd, bytes.TrimRight(buf.Bytes(), "\n"), nil)
	}

	match, err := resolveDocEntry(entries, args[0])
	if err != nil {
		return err
	}
	page, err := withSpinner("Fetching docs for "+match.Slug+"...", func() ([]byte, error) {
		return client.DocsPage(ctx, match.Slug)
	})
	if err != nil {
		return err
	}
	return outputError(output.PrintRaw(cmd.OutOrStdout(), page))
}

// loadDocsEntries reads and parses /llms.txt from the local 24h cache when
// pointing at the default SerpApi host, falling back to a live fetch on miss,
// expiry, parse failure, or --refresh. Only a valid parsed catalog is cached.
// Custom base URLs (e.g. tests) always fetch directly.
func loadDocsEntries(ctx context.Context, client *api.Client, refresh bool) ([]docEntry, error) {
	cachePath := ""
	if client.BaseURL() == api.DefaultBaseURL {
		cachePath = docsCachePath()
	}
	if !refresh && cachePath != "" {
		if data, ok := readFreshCache(cachePath, docsCacheTTL); ok {
			if entries := parseDocsIndex(data); len(entries) > 0 {
				return entries, nil
			}
		}
	}
	data, err := withSpinner("Fetching API catalog...", func() ([]byte, error) {
		return client.DocsIndex(ctx)
	})
	if err != nil {
		return nil, err
	}
	entries := parseDocsIndex(data)
	if len(entries) == 0 {
		return nil, &clierrors.APIError{Message: "Could not parse any API entries from /llms.txt (retry with --refresh)"}
	}
	if cachePath != "" {
		writeCacheBestEffort(cachePath, data)
	}
	return entries, nil
}

func docsCachePath() string {
	dir, err := os.UserCacheDir()
	if err != nil || !filepath.IsAbs(dir) {
		return ""
	}
	return filepath.Join(dir, "serpapi", "llms.txt")
}

func readFreshCache(path string, ttl time.Duration) ([]byte, bool) {
	info, err := os.Stat(path)
	if err != nil || time.Since(info.ModTime()) > ttl {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil, false
	}
	return data, true
}

func writeCacheBestEffort(path string, data []byte) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, "llms.txt.*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
	}
}

// parseDocsIndex extracts every API documentation link from SerpApi's llms.txt.
func parseDocsIndex(raw []byte) []docEntry {
	var entries []docEntry
	inAPIDocs := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			inAPIDocs = strings.EqualFold(trimmed, "## API Documentation")
			continue
		}
		if !inAPIDocs {
			continue
		}
		m := reDocsEntry.FindStringSubmatch(trimmed)
		if m == nil {
			continue
		}
		entries = append(entries, docEntry{
			Title:       strings.TrimSpace(m[1]),
			URL:         strings.TrimSpace(m[2]),
			Slug:        strings.TrimSpace(m[3]),
			Description: strings.TrimSpace(m[4]),
		})
	}
	return entries
}

func filterDocs(entries []docEntry, query string) []docEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return entries
	}
	qNorm := normalizeDocKey(q)
	out := make([]docEntry, 0)
	for _, e := range entries {
		if strings.Contains(strings.ToLower(e.Title), q) ||
			strings.Contains(strings.ToLower(e.Slug), q) ||
			strings.Contains(strings.ToLower(e.Description), q) ||
			(qNorm != "" && strings.Contains(normalizeDocKey(e.Slug), qNorm)) {
			out = append(out, e)
		}
	}
	return out
}

// resolveDocEntry maps an engine name or doc slug (such as "google_flights",
// "google", "extract", or "google-flights-api") to its entry in the live catalog.
func resolveDocEntry(entries []docEntry, raw string) (docEntry, error) {
	query := strings.TrimSpace(raw)
	if query == "" {
		return docEntry{}, &clierrors.UsageError{Message: "Engine name cannot be empty; run 'serpapi docs' to list available APIs"}
	}
	norm := normalizeDocKey(strings.TrimSuffix(strings.ToLower(query), ".md"))
	if norm == "" {
		return docEntry{}, &clierrors.UsageError{
			Message: fmt.Sprintf("No API documentation found for %q; run 'serpapi docs --search %s' or 'serpapi docs'", query, query),
		}
	}

	// 1. Exact slug match.
	for _, e := range entries {
		if strings.EqualFold(e.Slug, query) || normalizeDocKey(e.Slug) == norm {
			return e, nil
		}
	}
	// 2. Slug with common -api / -search-api suffixes.
	for _, suffix := range []string{"-api", "-search-api"} {
		want := norm + suffix
		for _, e := range entries {
			if normalizeDocKey(e.Slug) == want {
				return e, nil
			}
		}
	}
	// 3. Normalized title match (handles "google" -> "Google Search API" / "search-api",
	//    "home_depot" -> "The Home Depot Search API", etc.).
	for _, e := range entries {
		t := normalizeDocTitle(e.Title)
		if t == norm || strings.TrimPrefix(t, "the-") == norm {
			return e, nil
		}
	}
	// 4. Unambiguous substring match on slug or title.
	var matches []docEntry
	for _, e := range entries {
		if strings.Contains(normalizeDocKey(e.Slug), norm) || strings.Contains(normalizeDocTitle(e.Title), norm) {
			matches = append(matches, e)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		const maxShown = 8
		names := make([]string, 0, min(len(matches), maxShown))
		for _, m := range matches[:min(len(matches), maxShown)] {
			names = append(names, m.Slug)
		}
		more := ""
		if len(matches) > maxShown {
			more = fmt.Sprintf(" (+%d more)", len(matches)-maxShown)
		}
		return docEntry{}, &clierrors.UsageError{
			Message: fmt.Sprintf("Multiple APIs match %q: %s%s. Pass an exact slug, or run 'serpapi docs --search %s'",
				query, strings.Join(names, ", "), more, query),
		}
	}
	return docEntry{}, &clierrors.UsageError{
		Message: fmt.Sprintf("No API documentation found for %q; run 'serpapi docs --search %s' or 'serpapi docs'", query, query),
	}
}

func normalizeDocKey(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

func normalizeDocTitle(title string) string {
	t := strings.TrimSpace(title)
	for _, suffix := range []string{" Search API", " API"} {
		if strings.HasSuffix(t, suffix) {
			t = strings.TrimSuffix(t, suffix)
			break
		}
	}
	return normalizeDocKey(t)
}
