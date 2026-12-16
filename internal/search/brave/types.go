package brave

// This file holds the wire shapes of the Brave Search API, reduced to the
// fields this adapter acts on.
//
// Brave returns far more than the newsroom consumes — discussions, FAQs,
// infoboxes, locations, videos, rich callbacks — and grows it over time.
// Decoding only what is used keeps the adapter independent of additions: a
// new result type in Brave's payload is simply not read, rather than a
// parse failure.

// searchResponse is the top level of GET /res/v1/web/search.
type searchResponse struct {
	Query *queryInfo `json:"query"`
	Web   webBlock   `json:"web"`
}

// queryInfo carries Brave's account of the query it actually ran.
type queryInfo struct {
	// MoreResultsAvailable says whether another page exists. It is a pointer
	// because Brave omits the field rather than sending false, and "omitted"
	// must not be read as "no more pages" by the paging loop.
	MoreResultsAvailable *bool `json:"more_results_available"`
}

// webBlock is the web results container.
type webBlock struct {
	Results []webResult `json:"results"`
}

// webResult is one web search result. The contract needs title, url and
// description; page_age is read for provenance and is the reason this adapter
// maps the web vertical and not the news one.
//
// Brave also sends the page language, alternative excerpts (`extra_snippets`)
// and a family-friendly flag. None is decoded: the contract's SearchResult has
// no field for them, and a field the adapter cannot act on is one more thing
// to keep in step with a payload the vendor controls.
type webResult struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Description string `json:"description"`
	// PageAge is the page's date, based on its published or last modified
	// date. The format is not pinned by the contract; see parsePageAge.
	PageAge string `json:"page_age"`
}
