package webui

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The failure paths of the asset pipeline (issue #176). They cannot happen with
// the shipped tree — it is compiled in — but a broken import graph must fail
// loudly at startup instead of serving a half-rewritten SPA, so they are
// tested against a synthetic tree.

// tree builds an embedded-shaped tree from URL-ish keys.
func tree(files map[string]string) fstest.MapFS {
	out := make(fstest.MapFS, len(files))
	for name, body := range files {
		out[webRoot+"/"+name] = &fstest.MapFile{Data: []byte(body)}
	}
	return out
}

const shellDoc = `<!doctype html><html><head><link rel="stylesheet" href="/assets/styles.css" /></head>` +
	`<body><script type="module" src="/assets/app.js"></script><main id="main"></main></body></html>`

// A shell that references nothing: for the tests that only care about the
// module graph.
const bareShell = `<!doctype html><html><body><main id="main"></main></body></html>`

func TestLoadRejectsACycle(t *testing.T) {
	// a.js imports b.js and b.js imports a.js: their hashes would depend on
	// each other, so there is no order that produces a stable result.
	_, err := load(tree(map[string]string{
		"index.html": bareShell,
		"app.js":     `import "/assets/a.js";`,
		"a.js":       `import "/assets/b.js";`,
		"b.js":       `import "/assets/a.js";`,
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cycle")
}

func TestLoadRejectsADanglingReference(t *testing.T) {
	_, err := load(tree(map[string]string{
		"index.html": bareShell,
		"app.js":     `import "/assets/missing.js";`,
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "/assets/missing.js")
}

func TestLoadRequiresTheShell(t *testing.T) {
	_, err := load(tree(map[string]string{"app.js": `export const a = 1;`}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), shellName)
}

func TestLoadRejectsATreeWithoutTheShellDirectory(t *testing.T) {
	_, err := load(fstest.MapFS{"elsewhere/index.html": {Data: []byte(shellDoc)}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), webRoot, "the SPA sources must live under the embedded root")
}

func TestLoadHashesBottomUp(t *testing.T) {
	shell, err := load(tree(map[string]string{
		"index.html":   shellDoc,
		"app.js":       `import "/assets/core/util.js";`,
		"core/util.js": `export const ok = true;`,
		"styles.css":   `body { color: red }`,
	}))
	require.NoError(t, err)

	// The shell's references are rewritten to the hashed URLs of the assets.
	assert.Regexp(t, `/assets/app\.[0-9a-f]{16}\.js`, string(shell.index))
	assert.Regexp(t, `/assets/styles\.[0-9a-f]{16}\.css`, string(shell.index))
	// And the module's own import is rewritten too, so the browser fetches the
	// hashed dependency instead of a 404.
	appURL, ok := shell.hash["/assets/app.js"]
	require.True(t, ok)
	served := shell.byHash[appURL]
	assert.Regexp(t, `import "/assets/core/util\.[0-9a-f]{16}\.js"`, string(served))
	assert.NotContains(t, string(served), `"/assets/core/util.js"`)

	// A stylesheet carries no imports, so its URL is the hash of its own bytes.
	assert.Equal(t, contentURL("/assets/styles.css", []byte(`body { color: red }`)),
		shell.hash["/assets/styles.css"])
}

func TestRewriteRefsKeepsBinaryAssetsUntouched(t *testing.T) {
	body := []byte{0x00, 0x01, 0x02, 0xff}
	refs, err := refsOf("/assets/logo.png", body)
	require.NoError(t, err)
	assert.Empty(t, refs, "a binary asset cannot carry a module specifier")
	assert.False(t, isTextAsset("/assets/logo.png"))
	assert.True(t, isTextAsset("/assets/app.mjs"))

	out, err := rewriteRefs(body, map[string]string{"/assets/app.js": "/assets/app.deadbeef.dead.js"})
	require.NoError(t, err)
	assert.Equal(t, body, out)
}

func TestContentTypeCoversWhatTheAppShips(t *testing.T) {
	assert.Equal(t, "text/javascript; charset=utf-8", contentType("/assets/app.0123456789abcdef.js"))
	assert.Equal(t, "text/javascript; charset=utf-8", contentType("/assets/app.0123456789abcdef.mjs"))
	assert.Equal(t, "text/css; charset=utf-8", contentType("/assets/styles.0123456789abcdef.css"))
	assert.Equal(t, "application/octet-stream", contentType("/assets/thing.0123456789abcdef.bin"),
		"an unknown kind is not guessed")
}

func TestContentURLKeepsTheDirectoryAndExtension(t *testing.T) {
	url := contentURL("/assets/core/util.js", []byte("x"))
	assert.True(t, strings.HasPrefix(url, "/assets/core/util."), url)
	assert.True(t, strings.HasSuffix(url, ".js"), url)

	noExt := contentURL("/assets/LICENSE", []byte("x"))
	assert.True(t, strings.HasPrefix(noExt, "/assets/LICENSE."), noExt)
}
