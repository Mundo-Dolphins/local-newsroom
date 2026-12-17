# LLM provider rotation — v0.10

Status: Implemented (`internal/llm`, `internal/llm/factory`)
Updated: 2026-12-16

The model layer is a **pluggable layer**, exactly like search: an ordered list
of OpenAI-compatible endpoints can serve a run, one endpoint is abandoned only
when it is genuinely unavailable, a repeatedly failing endpoint is parked
rather than hammered, and every run records which endpoint actually wrote the
text. This document is the operator's guide to that layer.

```
llm.providers ──▶ factory.Build ──▶ llm.RotatingClient (an llm.Client)

   local ──▶ cloud ──▶ …           the order you wrote

        │  availability failure?  ──▶ next endpoint (#246)
        │  request rejected?      ──▶ stop, name the endpoint
        │  repeated failures?     ──▶ park, then expire (#246)
        └  answered ──▶ logged, and recorded in the manifest (#246)
```

Every stage of the pipeline — writer, verifier, final factual check,
researcher, planner, diff classifier — keeps holding an `llm.Client`. None of
them knows or cares whether that client is one endpoint or twenty: the rotation
is invisible to them, which is the point.

## 1. Configuring the rotation

An ordered list of endpoints under `llm.providers`:

```yaml
llm:
  providers:
    - name: local
      base_url: http://localhost:11434/v1
      model: llama3.1:70b
      timeout: 120

    - name: cloud
      base_url: https://api.example.com/v1
      model: gpt-4o-mini
      api_key:
        env: EXAMPLE_API_KEY
      quota_429_means_exhausted: true

  park_after_failures: 2   # 1-20, default 2
  park_minutes: 30         # 0 or more, default 30
```

The **order is the priority**. The first endpoint is the one the newsroom
prefers; the rest exist to be used when the earlier ones cannot answer.

`name` is required and must be unique. It is what a park is recorded under,
what a log line names, and what the run manifest reports.

`model` is required per endpoint. An endpoint only serves the model it serves,
so **the endpoint's model wins over whatever a stage asked for**: asking an
endpoint for a model it does not have is answered with a 404 everywhere, which
would look like the whole rotation being down.

`timeout` is per endpoint, in seconds. Leave it out and `llm.timeout` applies.

### The single-endpoint configuration still works

`llm.base_url` and `llm.model` keep working, and resolve to a rotation of one.
The endpoint gets a name derived from its host, so the log and the manifest
still have something to say:

```yaml
llm:
  base_url: http://localhost:11434/v1
  model: llama3.1:70b
```

### The two forms are mutually exclusive

Setting `llm.providers` alongside `llm.base_url`, `llm.model`, `llm.api_key`
or `llm.timeout` is **rejected**, not merged:

```
llm.providers is set, so llm.base_url, llm.model, llm.api_key and llm.timeout
are ignored; move them into the list
```

Accepting both would leave one of them silently ignored, and a rotation that
silently ignores half its configuration is worse than one that refuses to
start.

### Environment overrides

| Setting                  | Variable                   | Default |
| ------------------------ | -------------------------- | ------- |
| `llm.providers`          | `LLM_PROVIDERS`            | —       |
| `llm.park_minutes`       | `LLM_PARK_MINUTES`         | `30`    |
| `llm.park_after_failures`| `LLM_PARK_AFTER_FAILURES`  | `2`     |

The existing `--llm-base-url`, `--llm-model`, `--llm-api-key` and
`--llm-timeout` flags still override the file for the head endpoint.

### Credentials

A credential is **referenced, never stored**:

```yaml
api_key:
  env: EXAMPLE_API_KEY
```

Only the variable's name is read. The value never appears in the config file,
in `newsroom config show`, in a log line, or in the run manifest. An endpoint
that needs no credential at all — a local oMLX or Ollama on the same machine —
is a first-class configuration and is not forced to have a key.

## 2. When it falls back

The decision is **typed**, not a boolean. `llm.Classify` puts every failure
into one of three classes:

| Class           | What it means                                              | Falls back? |
| --------------- | ---------------------------------------------------------- | ----------- |
| `unavailable`   | no response, client timeout, 5xx, 429                       | **yes**     |
| `request`       | 4xx, an unusable body, an empty completion, any other error | **no**      |
| `abandoned`     | the caller went away (cancellation, deadline)               | **no**      |

Only an *availability* failure moves the run to the next endpoint. This is
deliberate and it is the single most important rule in this document.

A 4xx means your request is wrong — a bad model name, a rejected credential, a
malformed prompt. Retrying it against a different endpoint does not fix it; it
just makes the failure harder to read, and if the second endpoint happens to
accept it, you have silently rewritten your article in a different model's
voice. So a rejection stops the run and says who rejected it:

```
llm provider local rejected the request (request): Internal: unauthorized: invalid api key
```

The same reasoning covers a 200 with a body the client cannot use, and an
empty completion: those are the model misbehaving, not the endpoint being down.

Cancellation is checked **before** the provider error and returned unwrapped,
so the pipeline can tell "you went away" from "no endpoint could answer". A
cancelled request never parks an endpoint: nothing was wrong with it.

When every endpoint fails, the run gets **one** aggregated error naming every
endpoint and why, because from the run's point of view there was one failure:

```
all LLM providers failed: local: Internal: HTTP 503; cloud: Internal: connection failed: …
```

If every endpoint was already parked before the call, the message says so
instead, which is a different problem with a different fix:

```
all LLM providers failed: every provider is parked (local, cloud)
```

## 3. Parking

After `park_after_failures` consecutive availability failures an endpoint is
**parked**: skipped without being called, for `park_minutes`. The park is per
process, logged when it is taken, and expires on its own.

```
newsroom: LLM provider local parked until 14:32:07 after repeated failures
```

The default is two failures, not one. One dropped connection is ordinary on a
laptop; parking on the first one would make the rotation the least reliable
part of a run instead of the most.

### Daily quotas

`quota_429_means_exhausted: true` changes what a 429 means for that endpoint:
it parks until the **next UTC midnight** instead of for `park_minutes`.

```yaml
- name: cloud
  base_url: https://api.example.com/v1
  model: gpt-4o-mini
  api_key:
    env: EXAMPLE_API_KEY
  quota_429_means_exhausted: true
```

A daily quota does not recover in half an hour, so parking for the normal
window would mean re-trying a spent quota ten times an hour and burning
requests on calls that cannot succeed. Leave the flag off for an endpoint whose
429 is a burst limit, which does recover.

## 4. What is logged

One line per accepted answer, with the provider, the model and the duration:

```
newsroom: llm answered provider=cloud model=gpt-4o-mini duration=812ms attempts=2
```

One line per failure, and per rejection:

```
newsroom: llm provider failed provider=local model=llama3.1:70b duration=30.001s failure=unavailable error=Internal: HTTP 503
newsroom: llm request rejected by provider=local model=llama3.1:70b duration=143ms failure=request error=Internal: unauthorized: invalid api key
```

These go to **standard error**, so `newsroom run --format json | jq` still
works. The reason the accepted answer is logged at all is the one in the
ticket: without it, a run whose text came out short cannot be traced to the
model that wrote it.

Error bodies in those lines are capped, because a rotation logs every failure
and a provider that answers with a large HTML error page would otherwise put
that page in the log once per call.

## 5. What the run manifest records

`manifest.json` gains an `llm_provenance` section:

```json
"llm_provenance": {
  "provider": "cloud",
  "model": "gpt-4o-mini",
  "duration_ms": 812,
  "fallback": true,
  "attempts": [
    { "provider": "local", "outcome": "failed",  "duration_ms": 30001 },
    { "provider": "cloud", "outcome": "answered", "duration_ms": 812 }
  ]
}
```

The existing `model` section records the endpoint the run was **configured**
with, decided before any request was sent. This one records the endpoint that
**actually answered**. They differ exactly when it matters.

`outcome` is one of `answered`, `failed` or `parked` — a parked endpoint is
distinguishable from one that was called and failed, which is how you tell
"a park is still in effect" from "the endpoint is down again".

When `fallback` is true the run also gets a warning, the same promotion the
search provenance gets:

```
llm.fallback_used: the completion was answered by cloud, not by the first configured endpoint
```

No credential is recorded. Like the `model` section, `llm_provenance` has no
field for an API key, and its provider, model and attempt names are validated
to be credential-free before they can be written.

The section is **optional**: a run that never reached a writing stage records
nothing, and manifests written before the rotation existed still load.

## 6. Reading it with `config show`

```
newsroom config show
```

```
llm.providers    local=http://localhost:11434/v1,llama3.1:70b,cloud=https://api.example.com/v1,gpt-4o-mini
llm.park_minutes 30
llm.park_after_failures 2
```

The order is printed, and the credential is not. Which endpoints are *parked*
is not printed, because parking is per process: by the time `config show` runs
in its own process, nothing has failed yet, so there is nothing parked to
report. The parks a running process has taken appear in its log and in the run
manifest's `attempts`.

## 7. Troubleshooting

**Every endpoint failed, and they all say `unavailable`.** Nothing is
listening. Check the base URLs, and check whether the remote endpoint is
reachable *from this machine* — a laptop reaching a server on a LAN needs the
host's IP or hostname, not `localhost`.

**The run says `rejected the request`.** The endpoint is up and said no. Read
the code in the message: `unauthorized` means the credential, `endpoint not
found` usually means the model name, and anything else is the provider's own
complaint. This is not a fallback case, so no other endpoint was tried.

**An endpoint keeps disappearing mid-run.** It is parked. Wait out
`park_minutes`, or lower it; if it fails after every park, it is not a
fallback, it is a broken endpoint, and the honest configuration is to remove it
from the list.

**A cloud endpoint stops answering after a few calls.** A quota, most likely.
Set `quota_429_means_exhausted: true` on it so the park lasts until the quota
resets rather than expiring every half hour.

**The article sounds like a different model than you configured.** Check
`llm_provenance.fallback` in the manifest. If it is true, the run's warning
already told you which endpoint answered.

## 8. Testing it offline

`internal/llm` carries the offline proof, with no network beyond loopback:

- `rotation_test.go` covers the ordering, the fall-back-only-on-availability
  rule, parking and its expiry, the daily-quota park, the provider model
  winning, cancellation, the aggregated failure, and that a credential never
  reaches a log line.
- `failure_test.go` covers the classifier and the status the client stamps on
  every error.
- `internal/llm/factory` covers the single place that builds a client,
  including that a derived endpoint name never carries a credential.

An endpoint that is *down* in these tests is a reserved loopback port that was
closed again, so a connection is refused without a packet leaving the machine.