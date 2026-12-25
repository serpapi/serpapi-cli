package cmd

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const sampleLLMsTxt = `# SerpApi

> Real-time search engine results API.

## Pricing

- [Plans and Pricing](https://serpapi.com/pricing.md): Choose your plan.

## API Documentation

- [Google Search API](https://serpapi.com/search-api.md): Scrape Google search results in JSON format.
- [Google Light Search API](https://serpapi.com/google-light-api.md): Fastest Google Search API.
- [Google Flights API](https://serpapi.com/google-flights-api.md): Scrape Google Flights information.
- [Expedia Flights API](https://serpapi.com/expedia-flights-api.md): Scrape Expedia flight search results.
- [Amazon Search API](https://serpapi.com/amazon-search-api.md): Scrape Amazon product search results.
- [The Home Depot Search API](https://serpapi.com/home-depot-search-api.md): Scrape Home Depot product search results.
- [Apple App Store API](https://serpapi.com/apple-app-store.md): Scrape Apple App Store search results.
- [Extract API](https://serpapi.com/extract-api.md): Get clean Markdown for any URL.
- [Barnes & Noble API](https://serpapi.com/barnes-and-noble-api.md): Scrape Barnes & Noble search results.
- [Search Index](https://serpapi.com/search-index-api.md): SerpApi's own LLM-first search index.

## Use Cases

- [SEO](https://serpapi.com/use-cases/seo): Rankings and SERPs.
`

const sampleFlightsMD = `---
title: "Google Flights API"
engine: "google_flights"
---

# Google Flights API

## API parameters

| Parameter | Required | Description |
| --- | --- | --- |
| departure_id | No | Departure airport IATA code |
`

func TestDocsListsCatalogAsJSON(t *testing.T) {
	reqs := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/llms.txt" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, sampleLLMsTxt)
	})

	res := execute(t, "", "docs")
	if res.code != 0 {
		t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
	}
	u := reqs.only(t)
	if u.Path != "/llms.txt" {
		t.Fatalf("path = %q, want /llms.txt", u.Path)
	}
	if u.Query().Get("api_key") != "" {
		t.Errorf("docs must not send api_key, got %q", u.RawQuery)
	}

	var got []docEntry
	if err := json.Unmarshal([]byte(res.stdout), &got); err != nil {
		t.Fatalf("stdout is not JSON array: %v\n%s", err, res.stdout)
	}
	if len(got) != 10 {
		t.Fatalf("got %d entries, want 10", len(got))
	}
	if got[0].Slug != "search-api" || got[0].Title != "Google Search API" {
		t.Errorf("first entry = %+v", got[0])
	}
	if strings.Contains(res.stdout, `\u0026`) || !strings.Contains(res.stdout, "Barnes & Noble API") {
		t.Errorf("stdout should not HTML-escape &: %s", res.stdout)
	}
}

func TestDocsEmptyNormalizedNameNotFound(t *testing.T) {
	fakeAPI(t, respond(sampleLLMsTxt))

	for _, bad := range []string{"_", "-", ".md"} {
		res := execute(t, "", "docs", bad)
		if res.code != 2 || !strings.Contains(res.stderr, "No API documentation found") {
			t.Errorf("docs %q: exit=%d stderr=%s", bad, res.code, res.stderr)
		}
	}
}

func TestDocsSearchFiltersAndSupportsJQ(t *testing.T) {
	fakeAPI(t, respond(sampleLLMsTxt))

	res := execute(t, "", "docs", "--search", "flights", "--jq", ".[].slug")
	if res.code != 0 {
		t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
	}
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if len(lines) != 2 || lines[0] != "google-flights-api" || lines[1] != "expedia-flights-api" {
		t.Errorf("got %q, want google-flights-api and expedia-flights-api", res.stdout)
	}
}

func TestDocsFetchesEngineMarkdownByNameOrSlug(t *testing.T) {
	cases := []struct {
		arg      string
		wantPath string
	}{
		{"google_flights", "/google-flights-api.md"},
		{"google-flights-api", "/google-flights-api.md"},
		{"google", "/search-api.md"},
		{"amazon", "/amazon-search-api.md"},
		{"home_depot", "/home-depot-search-api.md"},
		{"apple_app_store", "/apple-app-store.md"},
		{"extract", "/extract-api.md"},
		{"search_index", "/search-index-api.md"},
	}

	for _, tc := range cases {
		t.Run(tc.arg, func(t *testing.T) {
			reqs := fakeAPI(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/llms.txt":
					fmt.Fprint(w, sampleLLMsTxt)
				case tc.wantPath:
					fmt.Fprint(w, sampleFlightsMD)
				default:
					http.NotFound(w, r)
				}
			})

			res := execute(t, "", "docs", tc.arg)
			if res.code != 0 {
				t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
			}
			if !strings.Contains(res.stdout, "# Google Flights API") {
				t.Errorf("stdout missing doc content: %q", res.stdout)
			}
			urls := reqs.list()
			if len(urls) != 2 || urls[1].Path != tc.wantPath {
				t.Errorf("requests = %v, want second path %s", urls, tc.wantPath)
			}
		})
	}
}

func TestDocsAmbiguousEngineListsMatches(t *testing.T) {
	fakeAPI(t, respond(sampleLLMsTxt))

	res := execute(t, "", "docs", "flights")
	if res.code != 2 {
		t.Fatalf("exit %d, want 2; stderr=%s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, "google-flights-api") || !strings.Contains(res.stderr, "expedia-flights-api") {
		t.Errorf("stderr should list matching slugs, got: %s", res.stderr)
	}
}

func TestDocsRejectsInvalidFlagCombinations(t *testing.T) {
	fakeAPI(t, nil)

	if res := execute(t, "", "docs", "google_flights", "--search", "foo"); res.code != 2 {
		t.Errorf("arg + --search: exit %d, want 2", res.code)
	}
	if res := execute(t, "", "docs", "google_flights", "--jq", "."); res.code != 2 {
		t.Errorf("arg + --jq: exit %d, want 2", res.code)
	}
	if res := execute(t, "", "docs", "--md"); res.code != 2 {
		t.Errorf("docs + --md: exit %d, want 2", res.code)
	}
}

func TestMarkdownFlagShorthand(t *testing.T) {
	t.Run("search --md sets output=md", func(t *testing.T) {
		reqs := fakeAPI(t, respond("# Coffee\n"))
		res := execute(t, "", "search", "engine=google", "q=coffee", "--md")
		if res.code != 0 {
			t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
		}
		if res.stdout != "# Coffee\n" {
			t.Errorf("stdout = %q", res.stdout)
		}
		if got := reqs.only(t).Query().Get("output"); got != "md" {
			t.Errorf("output param = %q, want md", got)
		}
	})

	t.Run("extract --md sets output=md", func(t *testing.T) {
		reqs := fakeAPI(t, respond("# Example\n"))
		res := execute(t, "", "extract", "https://example.com", "--md", "--api-key", "k")
		if res.code != 0 {
			t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
		}
		if got := reqs.only(t).Query().Get("output"); got != "md" {
			t.Errorf("output param = %q, want md", got)
		}
	})

	t.Run("archive --md sets output=md", func(t *testing.T) {
		reqs := fakeAPI(t, respond("# Archived\n"))
		res := execute(t, "", "archive", "abc123", "--md", "--api-key", "k")
		if res.code != 0 {
			t.Fatalf("exit %d, stderr=%s", res.code, res.stderr)
		}
		if got := reqs.only(t).Query().Get("output"); got != "md" {
			t.Errorf("output param = %q, want md", got)
		}
	})

	t.Run("conflicts rejected before request", func(t *testing.T) {
		fakeAPI(t, nil)
		for _, args := range [][]string{
			{"search", "engine=google", "q=coffee", "--md", "output=html"},
			{"search", "engine=google", "q=coffee", "--md", "--jq", "."},
			{"search", "engine=google", "q=coffee", "--md", "--all-pages"},
			{"archive", "abc123", "output=html", "--md"},
			{"account", "--md"},
		} {
			res := execute(t, "", args...)
			if res.code != 2 {
				t.Errorf("%v: exit %d, want 2; stderr=%s", args, res.code, res.stderr)
			}
		}
	})

	t.Run("400 error points to serpapi docs", func(t *testing.T) {
		fakeAPI(t, respondStatus(http.StatusBadRequest, `{"error":"Missing query parameter"}`))
		res := execute(t, "", "search", "engine=google_flights")
		if res.code != 1 {
			t.Fatalf("exit %d, want 1", res.code)
		}
		if !strings.Contains(res.stderr, "serpapi docs google_flights") {
			t.Errorf("stderr should hint serpapi docs, got: %s", res.stderr)
		}
	})
}
