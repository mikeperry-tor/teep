# Venice evidence from 2026-12-24

These samples support the [Venice plan](../venice_upgrade.md). The initial survey covers one attestation per model at `https://api.venice.ai`. The protocol comparison adds three observations. A separate [route comparison](#route-comparison) checks all ten models and both report targets. No sample establishes a trusted route, a fleet policy or an image approval.

## Capture and replay

The checkout IDs below refer to the original collection history on `venice_update`. Both checkouts used the same implementation as the plan baseline `8c95fb7f9995707d7f08d8fbe47df1ad78ee4a19`. Only files under `docs/plans/` changed between that baseline and either checkout.

[Catalog fields](models.json) retain IDs, capability flags and advertised prices for the ten entries with TEE or E2EE support in the response to `GET /api/v1/models`. The catalog extract omits the other 65 entries. Verify completeness against a fresh catalog before using the list. Prices alone cannot establish the cost of a probe. Each initial request to `GET /api/v1/tee/attestation` used the listed model and a fresh client nonce of 32 random bytes. All ten returned HTTP 200.

| Collection method | Evidence | Limit |
| --- | --- | --- |
| Default `teep verify venice --model MODEL --capture DIR` at `6cfacce6ae1466afa6f444a1d1950da461c84897` | [GLM dstack](dstack/report.txt) and [Qwen ACI compatibility](aci/report.txt) | Each ran a synthetic Venice E2EE probe. The reports include allowed failures. |
| Attestation GET only | Eight [survey responses](survey/) with method, endpoint, observed HTTP status, model, UTC request time, nonce and decoded response object | The collector accepted only HTTP 200 and retained the status in the survey metadata. JSON serialization can differ from the wire. No chat probe, collateral collection or complete teep report for these eight. |
| Separate public requests without credentials | [Gateway comparisons](public/compare.json), [Rekor log information](public/rekor-log.json) and GitHub attestation bundles below | These requests ran outside teep. They cannot fill missing exchanges in a replay. |

From the repository root, use a clean environment without a config override and a placeholder key. Follow the [replay instructions](../../../README_ADVANCED.md) for the limits of verification at capture time. Run each command separately. The CLI returns a nonzero status for a report mismatch. The original GLM capture also [lacks deployment sources](../../providers/venice/venice_support.md#policy-and-tests).

```sh
go build -o teep ./cmd/teep
VENICE_API_KEY=placeholder ./teep verify --reverify docs/plans/venice_2026-12-24/dstack
VENICE_API_KEY=placeholder ./teep verify --reverify docs/plans/venice_2026-12-24/aci
```

The two replays retain attestation bytes, collateral, verification requests, Intel issuer chains, TLS metadata and recorded probe outcomes. They omit chat exchanges, other response headers and the body of a Proof of Cloud HTTP 403. The peer status determines that refusal. Replay restores the probe result. It cannot prove transmission count, ordering, decryption or receipt verification.

## Protocol comparison

The [protocol extract](protocols.json) records a second catalog GET and two attestation GETs on GLM Flash and one on Qwen 2.5 7B. It preserves selected fields only. The catalog request used the Venice key. The attestation requests used fresh client nonces without credentials or chat traffic. `versionHeader` records `X-Venice-TEE-E2EE-Version`. The field names in `topLevelFields` are a subset of the response. Booleans in the summaries mean the named value was present and non-null. The digests identify the original response bodies, which this extract omits. The extract cannot reproduce or authenticate any of the three attestation responses.

All ten models advertised `v1`. The five models with dstack samples also advertised `near-v4`. Both GLM responses included `intel_quote`, `ohttp_attestation` and `ohttp_key_config` at the top level. The `near-v4` response also contained a gateway and four model attestations. The two GLM requests differed in path, version and signing algorithm. They do not isolate the effect of any one parameter. The Qwen request with the same `v1` header and `ecdsa` query as GLM returned an `api_version` field and neither OHTTP field.

The [Venice chat guide](https://docs.venice.ai/guides/features/tee-e2ee-models) describes the client and model keys for per-field encryption. The [migration guide](https://docs.venice.ai/guides/features/e2ee-migration.md) distinguishes this `v1` request from a sealed `near-v4` request. Neither procedure specifies an OHTTP key as an input to chat encryption.

In the NEAR reference proxy at `90369069c17ed643dabe7091c280746721551343`, the [attestation handler](https://github.com/nearai/inference-proxy/blob/90369069c17ed643dabe7091c280746721551343/src/routes/attestation.rs#L155-L160) can attach the OHTTP configuration when the caller omits `key_mode`. The [response constructor](https://github.com/nearai/inference-proxy/blob/90369069c17ed643dabe7091c280746721551343/src/types.rs#L82-L107) copies the nested key configuration into the flat field. The [router](https://github.com/nearai/inference-proxy/blob/90369069c17ed643dabe7091c280746721551343/src/routes/mod.rs#L27-L41) defines separate chat and OHTTP endpoints. This explains how a chat attestation can carry auxiliary data. It does not identify the deployed Venice revision or establish a Venice OHTTP service.

## Route comparison

The [route extract](routes.json) records one catalog GET and 16 attestation GETs with the Venice API key at checkout `38bdb9e4`. A separate HTTPS client sent no chat requests. Each attestation request used the indicated model and a fresh 32-byte client nonce. Omitted `versionHeader` and `signing_algo` mean the client sent neither the version header nor the signing algorithm query parameter, as in the [Venice attester](../../../internal/provider/venice/venice.go).

`reportTargetsPresent` checks the two [Makefile targets](../../../Makefile) against all 75 model IDs. For HTTP 200, `bodySha256` identifies the omitted body. `fields` lists selected nonempty fields. `echoMatches` compares the response model and nonce with the request. `sourceCount` and `sameSourceSetAsInitial` compare distinct (commit, file, file_sha256) triples from top-level manager actions of type `compose_up` or `compose_stage` with the initial survey. The extract omits error bodies and cannot replay or authenticate responses.

| Request | Observation |
| --- | --- |
| Ten listed models, default query | All returned HTTP 200. Five dstack responses had the same source sets as their initial samples. Five ACI compatibility responses listed a v2.1 key and shared one gateway compose digest. |
| Unlisted `e2ee-qwen3-5-122b-a10b`, default and explicit `v1` with `ecdsa` | Both returned HTTP 200 and echoed the requested ID. Both named `Qwen/Qwen3.6-35B-A3B-FP8` and referenced the same `pack-small-models.yaml` revision and digest as listed Qwen3.6. The echo cannot establish an authorized alias. |
| Unlisted `e2ee-glm-5-2-p`, same two queries | Both returned HTTP 404. The listed `e2ee-glm-5-3-p` returned ACI compatibility evidence on the default query. |
| Listed `e2ee-qwen3-6-35b-a3b`, same attestation path | Default and explicit `v1` with `ecdsa` returned dstack evidence. With `near-v4` and `ed25519`, the response retained a top-level quote and added gateway evidence and two model attestations. The two explicit requests changed both version and algorithm. |

These observations describe responses for particular inputs. They establish neither chat availability nor a verified workload. Use the [source checks](#additional-dstack-checks) below to distinguish the sampled deployments.

## Additional dstack checks

A separate local check used the [compose-manager verifier](../../../internal/attestation/compose_manager.go) on each dstack response. It supplied the NEAR format discriminator to exercise that verifier in isolation. At the collection baseline (`8c95fb7f`), Venice verification skipped these factors. The [Venice attester](../../../internal/provider/venice/venice.go) requires manager verification for dstack. The [GLM replay](../../../internal/integration/venice_december_test.go) checks the manager quote, TCB and actions with supplemental sources. The check used the GLM capture's Intel collateral and verification time for all five samples. It cannot establish independent collateral retrieval for the other four.

All five instance and manager quotes passed signature, certificate and debug checks. The manager measurements matched the instance, REPORTDATA bound the canonical actions and the client nonce, and the manager TCB status was `UpToDate`. Each instance's MRTD, RTMR1 and RTMR2 matched the [dstack-nvidia-0.5.15 values](../../../internal/provider/neardirect/policy_test.go). All five `info.vm_config` objects decode to the same parameters as the [published reproduction procedure](../../measurement_allowlists.md). The [GLM response](dstack/responses/0001_api.venice.ai_api_v1_tee_attestation.body) also labels `info.app_name` as `dstack-nvidia-0.5.11`. Treat both labels as provider claims.

For independent reproduction, check the [non-development release asset](https://github.com/Dstack-TEE/meta-dstack/releases/tag/v0.5.15) named `dstack-nvidia-0.5.15.tar.gz`. GitHub listed 502,747,007 bytes and SHA-256 `6dceb97c57cb2a875bc19293ab0264f01b7c98c287ab2018714a08f3bf2b7dcd`. Use [dstack-mr at v0.5.15](https://github.com/Dstack-TEE/dstack/tree/95f2351ad6cb9419569c7f59ffac02b7e6d2cbc5/dstack-mr). This collection compared quote measurements with existing reference values. It did not download or measure the release image.

For each distinct `compose_up` or `compose_stage` triple, retrieve the file at `https://raw.githubusercontent.com/nearai/cvm-compose-files/{commit}/{file}`. Compare its SHA-256 with `file_sha256` and apply `checkComposeImages`. All 60 distinct files matched their recorded hashes. The survey captures retain the action logs and source coordinates. They omit the public YAML files. The separate [GLM archive](../../../internal/integration/testdata/venice_glm_sources.json.gz) supplies the files for that replay. Repeat these checks against the pinned files before relying on the result.

| Models | Distinct files per model | Source result |
| --- | ---: | --- |
| GLM Flash | 56 | All passed the service image checks. |
| Both DeepSeek variants | 2 | Both passed. The models share both files. |
| Qwen3.6 and Qwen3.8 | 2 | Both reference [pack-small-models.yaml](https://github.com/nearai/cvm-compose-files/blob/e7470ad52dec670c89df19ee4f1ec1b80682d6ab/prod/pack-small-models.yaml#L315-L317). The verifier rejects `build` on `model-privacy-filter`. The file also uses [another local build](https://github.com/nearai/cvm-compose-files/blob/e7470ad52dec670c89df19ee4f1ec1b80682d6ab/prod/pack-small-models.yaml#L2274-L2276). |

All five flat OHTTP configs equaled the nested configs. Each Ed25519 signature verified over the hex-decoded configuration under its supplied key, as in the [reference implementation](https://github.com/nearai/inference-proxy/blob/90369069c17ed643dabe7091c280746721551343/src/attestation.rs#L493-L507). This consistency check cannot authenticate the signing key, prove that Venice serves an OHTTP endpoint or authorize its use.

## Public build and release evidence

For each subject digest, query `GET https://api.github.com/repos/{owner}/{repo}/attestations/sha256:{digest}`. The files below retain the signed bundles. The standalone check used `sigstore-go` v1.2.1 with teep's [embedded root](../../../internal/provider/tinfoil/certs/sigstore_trusted_root.json), one SCT, one transparency log, one observer timestamp, the SHA-256 artifact digest, the GitHub Actions OIDC issuer and each exact workflow identity below. All nine verified under those inputs. These sample identities require policy review before use as trust anchors.

| Repository and workflow under `.github/workflows/` | Ref | Bundle and matching captured Rekor entry |
| --- | --- | --- |
| `Dstack-TEE/private-ai-gateway`, `gateway-release.yml` | `refs/tags/gateway-stable-2026-12-19` | [Release](public/gateway-release.json) and [measurements](public/gateway-measurements.json) cover three files. No corresponding lookup in either replay. |
| `Dstack-TEE/dstack-examples`, `dstack-ingress-release.yml` | `refs/tags/dstack-ingress-v2.8` | [Ingress](public/dstack-ingress.json) matches ACI 0023. |
| `Dstack-TEE/dstack`, `verifier-release.yml` | `refs/tags/verifier-v0.6.5` | [Verifier](public/dstack-verifier.json) matches ACI 0025. |
| `redpill-ai/private-ai-launcher`, `build-image.yml` | `refs/tags/0.3.0` | [Launcher](public/private-ai-launcher.json) matches ACI 0027. |
| `nearai/compose-manager`, `build.yml` | `refs/heads/master` | [Collector](public/compose-manager-otelcol.json) matches dstack 0019. [Launcher](public/compose-manager-launcher.json) and [manager](public/compose-manager.json) cover the image digests but use different entries from 0018 and 0020. |
| `nearai/compose-manager`, `build.yml` | `refs/heads/master` | [Older manager](public/compose-manager-historical.json) matches [historical dstack 0018](../../../internal/integration/testdata/current/venice_dstack/responses/0018_rekor.sigstore.dev_api_v1_log_entries_retrieve.body). Historical 0017 remains unresolved. |

A match here requires the same outer log index and the same canonical entry body. Check the full signature, payload, log identity, inclusion and artifact relation again in production. A different entry for the same digest cannot authenticate the entry that teep recorded.

The [published release](https://github.com/Dstack-TEE/private-ai-gateway/releases/tag/gateway-stable-2026-12-19) and both gateway statements name the same SHA-256 values for `app_compose.json`, `docker-compose.yml` and `measurements.json`. Hash the exact UTF-8 strings in `attestation.evidence.app_compose` and its decoded `docker_compose_file` for the first two. The measurements predicate names commit `a4b52d3838054dd913fc31648904c03d979491e0`, the launcher digest and `dstack-0.6.7`. A release statement cannot establish what a launcher built at runtime.

The comparison records retain the public GitHub API paths, HTTP status, response byte counts and selected fields. `base` is the returned base commit. `returned` and `files` count array entries on that page. The records omit patches, commit messages and contributor data. The Rekor snapshot comes from `GET https://rekor.sigstore.dev/api/v1/log`. Treat its shard list and ordering as untrusted inputs.

## Production client checks

The commit references below identify the verification and chat code in
the local history. Those commits also include a later gateway help
correction in the README, CLI help and CLI tests.

The [redacted captures](verification.tar.gz) contain the two default
`teep verify venice --model MODEL --capture DIR` runs on 24 December
2026 at 15:42 UTC. The build used the verification code in `2259b2cf` with the canonical Phala
Cloud suite check in progress. These Venice routes use the Venice ECDSA
protocol. Each report records one successful encrypted probe. Neither
report establishes inference host identity.

| Directory | Model | Failed factors | Enforced failures |
| --- | --- | ---: | ---: |
| glm | `e2ee-glm-5-3-flash` | 4 | 0 |
| qwen | `e2ee-qwen-2-5-7b-p` | 16 | 0 |

The archive retains 79 GLM exchanges and 22 Qwen exchanges. It omits chat
requests and responses, error bodies and all response headers except
Intel issuer chains. It replaces two transport errors with a generic
diagnostic. All 56 GLM source responses match the [supplemental
archive](../../../internal/integration/testdata/venice_glm_sources.json.gz)
byte for byte. Replay uses the recorded probe outcome. It cannot verify
the original exchange.

The table gives the scores at capture time. Both reports predate
`aci_x25519_derivation` and `aci_keyset_binding`. Current replay marks
derivation inapplicable on both routes. Keyset binding does not apply
to GLM and fails on Qwen. Qwen also fails both session checks and, for the
recorded successful probe, both response checks. Replay reports 4 and 21 allowed
failures respectively, with no enforced failures. The GLM transparency
detail reports matching Fulcio certificate claims. The original wording
overstated [publisher verification](../../providers/near/near_attestation.md#teep-publisher-verification-defect).
The [Rekor coverage report](../../../README_ADVANCED.md#supply-chain-evidence-and-policy)
counts three direct matches and no image index matches for GLM. For Qwen
it identifies an empty search. The archived HTTP 404 label came from a
local status code. Exact report comparison exits with a mismatch for each
command. Inspect the factor results separately from the wording.

```sh
go build -o teep ./cmd/teep
sample=$(mktemp -d)
tar -xzf docs/plans/venice_2026-12-24/verification.tar.gz -C "$sample"
VENICE_API_KEY=placeholder ./teep verify --reverify "$sample/glm"
VENICE_API_KEY=placeholder ./teep verify --reverify "$sample/qwen"
```

The [public GitHub comparisons](public/go-compare.json) use the Go
attestation client without credentials, the GitHub JSON media type,
`per_page=1` and the verifier's 1 MiB bound. The extract retains the
response digest, length, counts and commit identifiers. It omits commit
messages, author details and patches. The first two reverse comparisons
place the candidate 66 commits behind the observed main branch tip and
the minimum 117 commits behind the candidate. The other responses cover
a one-commit difference and a divergent history. All four fit the bound.
The [ancestry verifier](../../../internal/attestation/gateway_template.go)
accepted the first three full responses and refused the divergent history.
The extract cannot reproduce the response digests offline. These observations
do not establish which release policy to trust.

The [capability extract](tool-capabilities.json) retains three booleans from
`model_spec.capabilities` for each tested model. The [Venice model
lister](../../../internal/provider/venice/models.go) fetched the catalog
separately. GLM advertises function calling and Qwen does not. Both
advertise encryption and attestation. The catalog cannot authenticate
a route or prove that any call succeeded.

## Live chat results

The [Venice integration test](../../../internal/proxy/integration_venice_test.go)
ran on 2026-12-24 with `-count=1 -race`. Each run used the named model.
The table records the status at teep's chat endpoint. It omits request and
response bodies, credentials and tool arguments. Times are UTC start times.

| Model | Start | TLS-only stream and buffered chat | Encrypted stream and buffered chat | Attestation report after encrypted chat | Three encrypted tool cases |
|---|---|---|---|---|---|
| `e2ee-glm-5-3-flash` | 17:49:23 | 200, passed | 200, passed | Passed | 200, completed without calls. All three skipped. |
| `e2ee-qwen-2-5-7b-p` | 17:51:02 | 200, passed | 200, passed | Passed | 400, all three failed. |

A second run with the [single-choice checks](../../../internal/e2ee/chat_choice.go)
in `e562083d` started at 20:12:25 UTC for GLM and 20:14:26 UTC for Qwen.
Both models passed the same five chat and report checks. GLM again
completed without calls. All three Qwen tool cases returned HTTP 400.

The runs with the shared event checks in `7fe8860e` started at 20:35:02 UTC
for GLM and 20:36:56 UTC for Qwen. The results matched the table.

Runs with the transport corrections in `805c8f11` started at 21:08:49 UTC
for GLM and 21:10:31 UTC for Qwen. The results again matched the table.

The tool cases request streaming and buffered completions and check tool
call fields. No run confirmed delivery of a complete tool call during
encrypted chat. Venice v1 leaves the tool arguments visible to the relay. HTTP 400 alone cannot identify the cause. These requests used
the Venice protocol. They provide no evidence of canonical ACI v2.1 support.
