package mojeek

// This file holds the wire shapes of the Mojeek Search API, reduced to the
// fields this adapter acts on.
//
// Mojeek returns more than the newsroom consumes — document size, clustering
// counts, relevance confidence, an image, a formatted last-crawled date — and
// it controls several of them with request parameters. Decoding only what is
// used keeps the adapter independent of additions: a field the vendor adds is
// simply not read, rather than a parse failure.

// searchResponse is the top level of GET /search with fmt=json: a single
// envelope object.
type searchResponse struct {
	Response responsePayload `json:"response"`
}

// responsePayload is the envelope's content.
type responsePayload struct {
	// Status is "OK", or "ERROR: <message>". Mojeek reports failures here
	// rather than through HTTP status codes, so it is read on every response.
	Status string `json:"status"`

	// Head carries the query and result-set metadata.
	Head responseHead `json:"head"`

	// Results carries the page of results.
	Results []result `json:"results"`
}

// responseHead is Mojeek's account of the result set.
//
// The counts that matter are `results` (the size of the whole set) and
// `return` (how many were served on this page): together they say whether
// there is another page, which is what the paging loop needs. `exact` says
// whether the total can be trusted at all, and `more` counts results the
// clusterer hid, which is worth recording because it explains a short page.
//
// Mojeek's head also carries the echoed query, a timer, the result offset and
// duplicate/excluded counts. None is decoded: the adapter reads none of them,
// and a field it cannot act on is one more thing to keep in step with a
// payload the vendor controls.
type responseHead struct {
	Return  int   `json:"return"`
	Exact   *bool `json:"exact"`
	Results int   `json:"results"`
	More    int   `json:"more"`
}

// result is one search result.
//
// Mojeek also sends a last-modified timestamp (`timestamp`), a match score
// (`score`) and a same-domain clustering flag (`mres`). None is decoded. The
// timestamp in particular is deliberately ignored even though it looks like a
// publication date: last-modified is not published, and citing a page as
// published on the day it was edited would be wrong. `score` has no place in
// a contract whose results carry rank, and `mres` is a clustering detail.
type result struct {
	URL   string `json:"url"`
	Title string `json:"title"`
	// Desc is the query-dependent snippet.
	Desc string `json:"desc"`
	// PDate is the published date in Unix seconds. 0 means Mojeek did not
	// report one, which is common.
	PDate uint64 `json:"pdate"`
}
