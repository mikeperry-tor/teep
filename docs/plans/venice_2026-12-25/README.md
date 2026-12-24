# Venice verification and chat on 25 December 2026

The original standalone, proxy and GLM protocol checks used revision `199ca06fcee4007c5d915af9bb64b9e294512148`,
the configured default routes at `api.venice.ai` and the default factor
policy. The [Venice guide](../../providers/venice/venice_support.md)
describes what each route authenticates. All times are UTC.

## Standalone verification

The [redacted archive](verification.tar.gz) contains independent runs of
`teep verify venice --model MODEL --capture DIR`. Each run used an
encrypted synthetic probe. Both probes passed. No enforced factor failed.

| Directory | Model | Evidence | Recorded exchanges after redaction | Allowed failures |
| --- | --- | --- | ---: | ---: |
| `glm` | `e2ee-glm-5-3-flash` | dstack | 79 | 4 |
| `qwen` | `e2ee-qwen-2-5-7b-p` | ACI/1 compatibility | 22 | 21 |

Each directory contains a manifest, the original report and the
verification exchanges. The archive preserves signed evidence and client
nonces. It omits chat requests and responses, HTTP error bodies and all
response headers except Intel issuer chains. Two transport failures use
generic error text. The 56 GLM source responses match the [supplemental
sources](../../../internal/integration/testdata/venice_glm_sources.json.gz).

From the repository root, run these commands with no configuration override.

```sh
sample=$(mktemp -d)
tar -xzf docs/plans/venice_2026-12-25/verification.tar.gz -C "$sample"
go build -o "$sample/teep" ./cmd/teep
VENICE_API_KEY=placeholder "$sample/teep" verify --reverify "$sample/glm"
VENICE_API_KEY=placeholder "$sample/teep" verify --reverify "$sample/qwen"
```

Both replays matched the archived reports exactly at the stated revision.
Replay checks the evidence at capture time and restores the recorded probe
outcome. It cannot establish what the service forwarded or which host
processed a chat. In particular, the Qwen report records allowed failures
for the keyset binding, both session checks, the receipt and the request
transformation. These observations apply to the two selected routes.

## Proxy chat

The [GLM events](glm.json) and [Qwen events](qwen.json) record separate
runs of the [Venice integration test](../../../internal/proxy/integration_venice_test.go).
Each file gives the exact command and the value of `VENICE_E2EE_MODEL`
in the `model` field. The test used `VENICE_API_KEY` from the environment.

The extracts retain case names, UTC times, outcomes, numeric report scores,
numeric chat errors, the reason for a tool coverage skip and the process
exit code. They omit general test output, credentials and inference content.
The [chat reader](../../../internal/proxy/venice_completion_test.go) requires
HTTP 200 and consumes the response before the test requests the report.
A score means both requests succeeded and the report passed the checks
for the selected route. A score gives counts only. The standalone reports
above belong to separate requests.

`NonStream` and `Streaming` explicitly disable E2EE for the TLS controls.
All other cases enable E2EE. `AttestationReport` uses streaming chat.

| Model | TLS controls | Encrypted text and report | Three encrypted tool cases | Test command exit |
| --- | --- | --- | --- | ---: |
| GLM | Both passed | All three passed | All skipped after completed replies without tool calls | 0 |
| Qwen | Both passed | All three passed | All failed with HTTP 400 before report retrieval | 1 |

No case established delivery of a complete tool call. HTTP 400 does not
identify the reason for refusal. These tests cover Venice v1 only.

GLM chat reports had four allowed failures. Qwen chat reports had 19.
The [response checks](../../api_support.md#compatibility-response-checks)
explain why the successful Qwen standalone probe reports two more failures.
The proxy records each missing receipt and unverified transformation in
the exchange counters and logs. Its cached report keeps both checks
separate. The test extracts do not capture those counters.

## Offline checks

The [admission tests](../../../internal/verify/venice_admission_test.go)
exercise required evidence and refusal before inference. The
[concurrent format tests](../../../internal/integration/venice_concurrent_formats_test.go)
check model isolation at one origin. The [proxy tests](../../../internal/proxy/venice_store_test.go)
check authorization reuse and exchange counters. These tests use local
fixtures or controlled services. They do not replay the chat events.

With live test opt-ins unset, run the following from the repository root.

```sh
go test -count=1 -race -v ./internal/verify ./internal/integration ./internal/proxy \
  -run '^Test(Venice.*|VerifyRun_ConcurrentVeniceFormats|VerifyRun_Venice.*|Integration_Venice_Fixture|CompatibilityKeyCustodyRefusal|ACICompatibilityReportCache)$'
```

## GLM protocol comparison

The [public response archive](protocol.tar.xz) pairs each numbered
`.json` request record with the exact `.body` response bytes. Each record
gives the request time, origin, path, method, model, client nonce, signing
algorithm, version header, HTTP status, response size and SHA-256 digest.
Only request 06 set `include_tls_fingerprint=true`. The collector sent
no credentials or chat requests.

All six GETs used `model=e2ee-glm-5-3-flash` and a fresh 32-byte client
nonce. The base path was `/api/v1/tee/attestation`. The version column
gives `X-Venice-TEE-E2EE-Version`. Every retained response returned
HTTP 200. A preliminary attempt at 02 failed the combined size and JSON check. The
collector repeated that request with a new nonce and used the existing
[10 MiB capture limit](../../../internal/capture/capture.go) for 02–06.
The production parser limits did not change.

| Record | Path suffix | Version | `signing_algo` | Body bytes | Nested model reports |
| --- | --- | --- | --- | ---: | ---: |
| 01 | none | v1 | ecdsa | 218107 | 0 |
| 02 | none | near-v4 | ecdsa | 1246606 | 5 |
| 03 | none | near-v4 | ed25519 | 1246446 | 5 |
| 04 | `/near/4` | near-v4 | ed25519 | 1246446 | 5 |
| 05 | `/near/4` | near-v4 | ecdsa | 1246602 | 5 |
| 06 | `/near/4` | near-v4 | ed25519 | 1246434 | 5 |

At the base path with ECDSA, changing the version header between 01 and
02 coincided with the appearance of a gateway and five model reports.
The [earlier comparison](../venice_2026-12-24/README.md#protocol-comparison)
recorded four model reports. In 02–06, the gateway and each model echoed
the client nonce and specified the requested algorithm. The top-level
model name and all five nested names were `z-ai/glm-5.3-flash`. Each batch
repeated the same signing public key across the five reports. Exactly
one nested Intel quote matched the top-level quote in each response.
These comparisons do not authenticate a key, establish the lifetime or
membership of a replica set, or demonstrate a sealed chat exchange.

At the stated revision, [ParseGatewayResponse](../../../internal/provider/nearcloud/parser.go)
rejected each complete response in 02–06 before model selection because
it exceeded [1 MiB](../../../internal/provider/nearparse/objects.go).
A separate offline diagnostic passed each original `model_attestations`
array to [Models.UnmarshalJSON](../../../internal/provider/nearparse/model.go).
Each array fit the limit but lacked the required `tls_cert_fingerprint`.
The gateway also lacked this field, including in 06. The [NEAR Cloud
attester](../../../internal/provider/nearcloud/nearcloud.go) compares the
gateway fingerprint with the TLS peer. Its parser also rejects a direct
model representation alongside a gateway envelope. Increasing the size
limit alone would leave both differences unresolved. Keep the existing
Venice v1 routes and NEAR Cloud verification rules separate.

## Tool and provider comparison

**Unverified live observations, 25 December 2026.** The new tool, Phala,
NEAR and Venice checks below have no committed captures. At the next
authorized repeat, before using these results for a protocol decision,
add redacted attestation captures and chat summaries without inference
content. The offline GLM checks use the committed archive above.

The additional teep checks below used `a1fc52d8` with default
enforcement unless specified. The native NEAR comparison also used the
2 MiB gateway response limit from `0fd22fe2`. A temporary build observed Venice HTTP bodies
immediately before dispatch and after receipt. It buffered each stream
before relay, so it cannot establish delivery timing. No chat bodies
were retained. These checks cannot establish fleet behavior. The comparison used the
[synthetic weather request](../../../internal/proxy/integration_common_helpers_test.go)
with streaming and 128 output tokens. The three original Venice tool
cases all selected the named function. For this comparison, vary only
`tool_choice` within each row. A call means that the reply contained
the requested function with a JSON string for the location and finished
with `tool_calls`. Text means a reply with content, no calls and `stop`.

| Route | Named | auto | required | none |
| --- | --- | --- | --- | --- |
| GLM Flash, Venice TLS | Call | Call | Call | Output limit, no call |
| GLM Flash, teep with Venice v1 | Text | Text | Text | Text |
| Qwen 2.5 7B, Venice TLS | 400 | 400 | 400 | 400 |
| Qwen 2.5 7B, teep with Venice v1 | 400 | 400 | 400 | 400 |
| Qwen3 VL 30B, Venice TLS | 400 | 400 | 400 | Text |
| Qwen3 VL 30B, teep with Venice v1 | Text | Text | Text | Text |
| Qwen 2.5 7B, Phala TLS | Call | Call | Untested | Untested |

The TLS controls called the providers directly. Both Qwen models
completed Venice TLS text controls without tools. With tools and no
`tool_choice`, both returned 400 over TLS. Venice listed function calling
for GLM and Qwen3 VL, and excluded it for Qwen 2.5. Phala served
`qwen/qwen-2.5-7b-instruct` at `tee.redpill.ai`. This comparison does
not establish that the providers used the same deployment.

For GLM the named and automatic requests through teep with E2EE disabled
also produced calls. With both choices, the
temporary build found the literal JSON strings `"tools"`, `"get_weather"`
and `"tool_choice"` in outgoing bodies. Only the TLS controls contained
`"tool_calls"` in the raw upstream stream. This check did not validate
the outgoing schema or choice value. The encrypted GLM results
persisted at 512 tokens and with the Venice system prompt disabled at
256 tokens. The same literal checks on encrypted Qwen3 VL
gave the same result as encrypted GLM. The streams already differed
before response processing. The observations cannot tell
whether Venice removed fields, a backend ignored them or a model emitted
ordinary text. The Qwen3.6 encrypted attempts returned 502 then 503 and
provide no tool evidence.

A second diagnostic build included the NEAR instance ID correction
in `1e3f43d1`. It decoded the outbound `tools` and `tool_choice` just before
sending the GLM request. The complete tool definition and choice matched
the synthetic inputs in all four combinations of named or automatic
choice and TLS or v1. The TLS replies contained valid calls. Both v1
replies again lacked the literal `"tool_calls"` in the stream. The
decrypted content was neither a JSON object nor text containing the
literal `<tool_call>` marker. This experiment checks the client end of
the connection. It cannot establish what the gateway sent to the model.

The published [GLM template](https://huggingface.co/zai-org/GLM-5.3-Flash/raw/main/chat_template.jinja)
and [Qwen template](https://huggingface.co/Qwen/Qwen2.5-7B-Instruct/raw/main/tokenizer_config.json)
render tools. Neither establishes the deployed template.
[vLLM](https://github.com/vllm-project/vllm/blob/0e94d321cae600b177156c72d74fcf8dc887780a/vllm/entrypoints/serve/utils/tool_calls_utils.py#L41-L59)
can finish a named call with `stop`. This distinction cannot explain a reply
without a call field. The [shared test reader](../../../internal/proxy/venice_completion_test.go)
accepts `stop` for a named call and requires `tool_calls` for an automatic
call. Both require a complete response. The synthetic checks expect
choice zero or an omitted index in every choice, including the final
event. The [tool checks](../../../internal/proxy/integration_common_helpers_test.go)
require a consistent ID and type for each stream index, distinct IDs,
the requested function and a nonempty string for the location. A text
reply alone cannot establish tool delivery.

## Independent gateway checks

A Phala TLS inference succeeded with authentication. A separate
`teep verify phalacloud --model qwen/qwen-2.5-7b-instruct` run failed
[canonical suite selection](../../../internal/provider/aci/canonical.go)
because the keyset advertised another suite alongside v2.1.
Public Venice Qwen and Phala responses advertised the same digest
and the OHTTP suite. Both candidate Venice ACI paths
`/api/v1/aci/attestation` and `/v1/aci/attestation` returned 404.
These fresh observations have no retained capture. The
[signed comparison](../../../internal/provider/aci/statement_comparison_test.go)
covers separate samples. The [gateway specification](https://github.com/Dstack-TEE/private-ai-gateway/blob/2b840d6ce5b4a842fa5a0cb8b96daf517c7662b6/spec/ohttp-e2ee.md#12-earlier-versions)
specifies coexistence through at least 10 February 2027. It does not
establish Venice forwarding or authorize a second trust authority.

## NEAR identities and quote bindings

In each archived GLM batch 02–06, entries 1 and 2 share an instance
ID and entries 3 and 4 share another. Entry 5 has a third ID. The RTMR3
instance ID event payloads have the same grouping. All five Intel quotes
differ. Comparing these fields does not verify event log integrity.

For each batch, use the recorded request time and client nonce.
[Offline TDX verification](../../../internal/attestation/tdx.go) passed
certificate chain and quote signature checks for all five gateways and
25 nested models. The first 32 REPORTDATA bytes matched the signer
address padded on the right with zeros. The last 32 matched the client
nonce. The Ed25519 model public keys matched the addresses directly.
For ECDSA, adding the uncompressed point prefix to the 64 reported
bytes gave the key whose [address](../../../internal/provider/venice/reportdata.go)
matched the quote. This agrees with the [SDK binding without a fingerprint](https://github.com/nearai/inference-sdk/blob/c78fad86a4a6bc222518041f7b772f7d36891f2a/go/verification.go#L325-L380).
It does not bind the Venice TLS peer, establish current revocation status
or replace full model and gateway verification.

Additional live checks have no retained capture. NEAR Cloud returned
five reports for GLM with the same grouping of IDs and three model TLS
fingerprints. One response occupied 1,032,066 bytes. Native verification
rejected repeated IDs. Native verification of
`Qwen/Qwen3-VL-30B-A3B-Instruct` succeeded under default policy.
The [NEAR collector](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/services/src/inference_provider_pool/mod.rs#L4783-L4826)
appends reports from multiple fleets. The samples do not identify the
source of each entry. The [instance checks](../../providers/near/near_attestation.md#nearcloud-model-instances)
preserve every report.

Public Venice Ed25519 v4 responses for Qwen3.6 and Qwen3.8 contained
one and two distinct instance IDs respectively. Both
omitted TLS fingerprints and combined a direct report with the gateway
batch. Only the gateway and nested model quotes were checked. Their
signatures, certificate chains and address and nonce bindings passed
the same offline checks. No sealed inference was sent.

## Phala Cloud v2.1

A public GET to `https://tee.redpill.ai/v1/aci/attestation` at
22:38:53 UTC on 25 December 2026 used a fresh client nonce and no
credentials. The [public body](../../../internal/provider/aci/testdata/canonical_ohttp.json)
and [nonce and time](../../../internal/provider/aci/ohttp_test.go)
let the offline test check the quote, binding to the complete keyset,
custody chains and selection of v2.1 alongside OHTTP. Run
`go test -race -count=1 -run '^TestCanonicalOHTTP$' ./internal/provider/aci`.
This evidence does not establish current revocation status or prove
which key a separate chat used.

The [status extract](phala.json) records separate live checks on the
standard gateway with default policy and the shared OHTTP validation.
Run `teep verify phalacloud --model qwen/qwen-2.5-7b-instruct` with
`PHALA_API_KEY`. The probe passed session, keyset, custody, encryption
and receipt checks. The final request transformation and X25519
derivation remained allowed failures. The extract lists selected checks
only. Two synthetic requests through `teep serve` with the same model
and provider prefix returned text and a stop reason. The stream also
returned the end marker. The buffered client result does not establish
an upstream JSON response. These chat results do not record the proxy
receipt counters. The extract omits inference content, credentials and
session keys and cannot reproduce the live exchanges. It supplies no
evidence about the rapid gateway or Venice forwarding.

The [proxy chat tests](phala-proxy.json) used `PHALA_API_KEY` with
no model override. Run
`go test -race -count=1 -v -run '^TestIntegration_PhalaCloud(_Embeddings)?$' ./internal/proxy`.
The [two chat cases](../../../internal/proxy/integration_phalacloud_test.go)
required a v2.1 derivation result and one successful receipt check each
after the complete response. Both recorded allowed transformation
failures. The embeddings case used a dummy key and a local TLS server
for `qwen/qwen3-embedding-8b`. Teep refused the request before connecting. These results do not prove the exact bytes forwarded by
the gateway.

## Additional Venice v4 routes

The [public extracts](near-v4.json.gz) cover four GETs to
`https://api.venice.ai/api/v1/tee/attestation/near/4` on 25 December
2026. Each used Ed25519, a separate client nonce and no credentials.
The extract records the original response length and SHA-256 digest,
request metadata, upstream model, gateway and model quotes, signer
addresses, model public keys, instance IDs and manager evidence. It
omits the flat copy of the selected model, GPU payloads, TLS data and
other fields. It cannot verify the full envelope or authorize chat.

| Model | Reports | Distinct instance IDs | Deployments per report | First local build refusal |
| --- | ---: | ---: | --- | --- |
| `e2ee-qwen3-6-35b-a3b` | 1 | 1 | 2 | Report 1, privacy filter |
| `e2ee-qwen3-8-27b` | 2 | 2 | 2, 1 | Report 1, privacy filter |
| `e2ee-deepseek-v4-1-flash-1017` | 2 | 2 | 1, 15 | Report 2, GLM service |
| `e2ee-deepseek-v4-1-flash-1017-abliterated` | 2 | 2 | 1, 15 | Report 2, GLM service |

The four gateway and seven model quotes passed the offline signature,
chain and address and nonce checks above. Each nested model key matched
its signing address. For each model, [VerifyComposeManager](../../../internal/attestation/compose_manager.go)
also checked its manager quote at the recorded time, the matching
measurements, action digest and client nonce. These checks do not
establish current collateral status or full event log integrity.

The direct source check completed for all seven reports on retry. Three
passed. The other four failed on the local builds in the table. A
separate replay used the local NEAR checkout, the retained
[GLM sources](../../../internal/integration/testdata/venice_glm_sources.json.gz)
and public files from the NEAR repository. To repeat the comparison,
collect the distinct `compose_stage` and `compose_up` files by commit
and path as in the [source procedure](../venice_2026-12-24/README.md#additional-dstack-checks).
All 18 distinct files matched their recorded SHA-256 digests. Applying
the production source check to each action log rejected
[the privacy filter](https://github.com/nearai/cvm-compose-files/blob/241a8809cc999e841d79b37a20358599b01aa1a0/prod/pack-small-models-7gpu.yaml#L318)
or [the GLM service](https://github.com/nearai/cvm-compose-files/blob/3e3fa7cb0a5515bbd4a60ff39e4b440e94b2976e/prod/GLM-5.3-Flash-SGL-TP4.yaml#L168)
on at least one report per route. The rule covers every service in
each recorded file. A file hash cannot identify the image built locally.
No sealed chat was attempted.

For GLM in archived batches 02–06, each repeated pair has an identical
TDX header and report body for both the model and the manager. The
signatures differ. The [NEAR backend collector](https://github.com/nearai/cloud-api/blob/b4b9b804d6f2f6a97336c12a3888b1e5e3be214d/crates/inference_providers/src/attested/nearai/attestation.rs#L438-L468)
can collect observations by backend index. A repeated observation
does not prove that a distinct machine exists. See the [deployment comparison](../venice_2026-12-26/README.md#glm-deployment-evidence).

## Native NEAR Cloud v4

On 25 December the [v4 configuration](../../../README_ADVANCED.md#near-ai-cloud-gateway-tls-pinning)
selected `Qwen/Qwen3-VL-30B-A3B-Instruct` at `cloud-api.near.ai`.
With `NEARAI_API_KEY` and default enforcement, run
`teep verify nearcloud --model Qwen/Qwen3-VL-30B-A3B-Instruct`.
The [redacted result](native-v4.json) records a sealed v4 stream and a passing `e2ee_usable` check.
The allowed failures were `tee_hardware_config`, `cpu_gpu_chain`,
`measured_model_weights`, `cpu_id_registry`, `compose_manager_actions`,
`gateway_tee_boot_config` and `gateway_cpu_id_registry`.

Both client modes passed
`go test -race -count=1 -v -run '^TestIntegration_NearCloudV4$' ./internal/proxy`.
The [integration test](../../../internal/proxy/integration_nearcloud_test.go)
uses a fresh proxy for each mode and checks that `e2ee_usable`
reports v4 for the same model under the online policy. The [offline tests](../../../internal/e2ee/near_v4_test.go)
use the [SDK vectors](https://github.com/nearai/inference-sdk/blob/c78fad86a4a6bc222518041f7b772f7d36891f2a/test-fixtures/e2ee-v4.json).
No chat content, keys or replayable live sessions were retained.
These results cover native text chat only. They cannot establish
Venice forwarding, tool behavior, engine input or fleet-wide replay
protection.

### Native Qwen tool choice

The [synthetic tool comparison](#tool-and-provider-comparison) used
128 output tokens through `teep serve`. The model, tool definition and
prompt stayed fixed across all [eight requests](native-v4-tools.json).
Named, automatic and required choice returned HTTP 400 with both
`stream` values. With `none`, both modes returned text and `stop`.
No provider error body was retained.

The published Qwen3 VL commands in the
[seven-GPU deployment](https://github.com/nearai/cvm-compose-files/blob/33fbd1426c6ae396590cf4c0b8b58ef290dd859b/prod/pack-small-models-7gpu.yaml#L3002-L3016)
and [other small-model deployment](https://github.com/nearai/cvm-compose-files/blob/33fbd1426c6ae396590cf4c0b8b58ef290dd859b/prod/pack-small-models.yaml#L1957-L1971)
omit `--tool-call-parser` and `--enable-auto-tool-choice`.
For a tokenizer outside the Mistral and Harmony paths,
[vLLM](https://github.com/vllm-project/vllm/blob/0e94d321cae600b177156c72d74fcf8dc887780a/vllm/renderers/online_renderer.py#L348-L376)
can reject those three choices before template rendering when tool
parsing is unavailable. The `none` control avoids that check. The
observations match this behavior. They do not identify the running
vLLM revision or the rejecting component. They also cannot explain
why Venice v1 returned text for the same model name.

The live observations remain independently unverified. Check for a
versioned redacted capture at the final integration checkpoint before
using these observations as replay evidence.
