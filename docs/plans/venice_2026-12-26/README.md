# GLM deployment evidence

The [attestation extracts](glm.json.gz) contain the public fields needed to
compare NEAR Cloud and Venice on 26 December 2026. Each record includes
the request path, fresh client challenge, UTC time, size and SHA-256 of the
original response. The extracts omit credentials, GPU payloads and parts
of the action history. The action digest refers to the original history.
The selected actions alone cannot authenticate it.

Both responses contain a gateway quote and five model quotes.
[Offline TDX verification](../../../internal/attestation/tdx.go) at capture
time passed parsing, signature and chain checks for all twelve quotes.
Every REPORTDATA suffix matched its request nonce. For NEAR Cloud the
prefix matched SHA-256 of the decoded signing address and TLS fingerprint
in that order. For Venice it matched the decoded address. All ten model
addresses matched their Ed25519 public keys. The gateways supply addresses.
These checks establish neither online revocation status nor fleet membership.

Both batches group the same way by instance ID.

| ID prefix | Reports per batch | Selected compose operations |
| --- | ---: | --- |
| `19aea169` | 2 | Two proxies at `b79a9595`, then updates at `5a6e910a` |
| `78ca8618` | 2 | Same two revisions |
| `668a317b` | 1 | Shared model host at `cfe77767` |

Each retained `compose_up` file digest matched the bytes at its Git revision in
[NEAR's repository](https://github.com/nearai/cvm-compose-files).
The [gateway gap](../../attestation_gaps/near_gateway_integrity.md#multiple-inference-proxies-on-one-cvm)
explains the limit on interpreting these groups. No inference used these batches.

## Sealed tool delivery

These 26 December 2026 observations are independently unverified.
[Sealed chat](../../providers/venice/venice_support.md#sealed-chat-through-near)
does not support capture or replay. Add redacted evidence at final
integration if the codec can retain the authentication evidence without
saving inference content.

Each check used a fresh `teep serve` with one explicit `near-v4` route,
default enforcement and a synthetic request based on the
[integration tool schema](../../../internal/proxy/integration_common_helpers_test.go).
Set `max_tokens` to 512. Run both a named function and `auto`, each
buffered and streamed. For the Qwen controls set
`chat_template_kwargs.enable_thinking` to `false`. This asks the model to
disable thinking. The client cannot confirm the template setting.

For a positive result the client required HTTP 200, one choice at index
zero, one call ID, the requested function and JSON arguments containing
the requested location. It checked the finish reason and required
`[DONE]` for streams. The matching model report had no enforced failure.
Both `tee_reportdata_binding` and `e2ee_usable` passed and the latter
identified NEAR v4. A report alone cannot establish delivery.

| Venice ID | Upstream model | Named, buffered / streamed | Automatic, buffered / streamed |
| --- | --- | --- | --- |
| `e2ee-deepseek-v4-1-flash-1017` | `deepseek-ai/DeepSeek-V4.1-Flash-1017` | Call / call | Call / call |
| `e2ee-deepseek-v4-1-flash-1017-abliterated` | `deepseek-ai/DeepSeek-V4.1-Flash-1017-abliterated` | Call / call | Call / call |
| `e2ee-qwen3-6-35b-a3b` | `Qwen/Qwen3.6-35B-A3B-FP8` | Length limit / length limit | Length limit / length limit |
| `e2ee-qwen3-8-27b` | `Qwen/Qwen3.8-27B` | Client timeout / call | Call / HTTP 504 |

The DeepSeek named results come from repeats. The initial reader
required `tool_calls` for every function. All four named repeats
returned `stop` with a complete call. The
[vLLM implementation](https://github.com/vllm-project/vllm/blob/0e94d321cae600b177156c72d74fcf8dc887780a/vllm/entrypoints/serve/utils/tool_calls_utils.py#L41-L59)
permits this finish. The result does not identify the deployed software.

All four Qwen3.6 default repeats ended with `length` and no call.
With thinking disabled in the request, all four returned calls with
`tool_calls` at the same token limit. The same control on Qwen3.8 had two
180-second client timeouts on buffered requests and two HTTP 504
responses on streams. Neither setting gave reliable Qwen3.8 delivery.

These checks do not establish the cause of a timeout, the template
revision, tool execution, the exact request after decryption or a
signed forwarding receipt. The [v1 results](../venice_2026-12-25/README.md#tool-and-provider-comparison)
use a different protocol.

## Integration and reports

These 26 December checks remain independently unverified. Retain redacted
reports at final integration before treating them as deployment evidence.
The live runs used an isolated checkout and the authorized keys. The
report run omitted the Chutes and NanoGPT targets because neither key
was available. The repeat used a separate capture directory.

Both `make -k reports` runs completed Tinfoil Cloud, NEAR Direct and
the two default Venice reports. The NEAR Cloud GLM report stopped on
[repeated instance IDs](#glm-deployment-evidence). Phala Cloud returned
an empty session array twice for `phala/deepseek-v3.2`. With no session
to audit, [session verification](../../../internal/provider/phalacloud/sessions.go)
blocked the report. The Phala Cloud integration target uses
`qwen/qwen-2.5-7b-instruct`. A separate standalone check of that model
passed with the same credentials.

A separate run of `TestIntegration_Venice` with
`VENICE_E2EE_MODEL=e2ee-qwen-2-5-7b-p` passed both TLS controls and
the report check. Both encrypted text requests returned HTTP 502.
A separate repeat of the three encrypted text and report cases
passed. All three encrypted tool cases returned HTTP 400 on the
initial run. A later text success cannot establish tool coverage.

The full `make -k integration` repeat used the shared tool completion
checks. Tinfoil Cloud and NEAR Direct passed, including the selected tool
cases. The concurrent provider test and NEAR Cloud failed with repeated
instance IDs. Both native NEAR Cloud v4 text cases passed. The five
Venice GLM text and report cases passed. All three GLM tool cases
skipped because no call arrived. Both Venice Qwen3.8 v4 text cases
failed in each run. Earlier successes do not establish availability.
The subsequent multipart change passed the live NEAR Direct audio test.
Phala Cloud passed on its integration model. Chutes and NanoGPT skipped
live checks. The Tinfoil Direct fixture was unavailable.

A separate control changed only the two model identifiers in
[`TestIntegration_VeniceV4`](../../../internal/proxy/integration_venice_test.go)
in a temporary copy. With `e2ee-deepseek-v4-1-flash-1017` and the
upstream model listed above, both text modes passed. This result does
not explain the Qwen3.8 failures.

## GLM verification with repeated VM IDs

Separate checks on 26 December used the [shared parser](../../../internal/provider/nearparse/model.go)
with the default factor policies. Each standalone check returned five
model reports with three distinct IDs. The nonce, TDX quote signature
and REPORTDATA binding checks passed on all three routes.

| GLM 5.3 Flash route | Standalone `e2ee_usable` | Buffered and streaming proxy chat |
| --- | --- | --- |
| NEAR Cloud v3 | Passed | Both passed |
| NEAR Cloud v4 | Failed, enforced | Both failed |
| Venice v4 | Failed, allowed | Both failed |

The NEAR Cloud v3 proxy report check also passed. The v4 proxy checks
used a temporary copy of the integration tests with the model IDs set to
`z-ai/glm-5.3-flash` and the Venice alias `e2ee-glm-5-3-flash`.
Both standalone v4 probes returned HTTP 429 on two repeats, including
a sequential run after more than a minute without traffic. The Venice
command exited successfully because policy allows this factor to fail.
These results remain independently unverified. Retain redacted evidence
at final integration.
