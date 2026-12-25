# Venice provider support

Configure `[providers.venice]` with `api_key_env = "VENICE_API_KEY"` or use
the [environment setup](../../../README.md). The default origin is
`https://api.venice.ai`. Both configurations enable E2EE by default.
With `e2ee = false`, the relay can read the entire chat over its TLS
connection. This setting controls proxy encryption. Standalone verification
can still send a synthetic encrypted chat to test the key.

Standalone verification sends at most one encrypted chat after it checks
the report and all replicas. The model echo must match and the quote must
bind the key. ACI requires a current keyset. Both commands enforce custody
by default and support the same [KMS identity exception](../../attestation_gaps/aci_gateway.md#aci-encryption-suites).
Teep checks the validity period of verified NRAS responses before sending.
A pending `e2ee_usable` result does not prevent its own probe. If the test
cannot run, an enforced `e2ee_usable` fails. Offline verification and replay
send no chat, even if a replay has no recorded result.

The probe and encrypted proxy use the same request preparation and
the configured relay authority. The probe owns a separate TLS client
and closes it after the attempt. The quote binds the encryption key.
It does not bind the relay TLS certificate.

The proxy and standalone verification each make at most one
[inference attempt](../../transport/retries.md#venice-and-nanogpt),
even if connection setup fails. The [Venice migration guide](https://docs.venice.ai/guides/features/e2ee-migration)
specifies HTTP 421 with `e2ee_attestation_stale` for sealed `near-v4`.
It does not specify a structured stale-key error for the v1 routes
that teep uses. Teep does not infer key rejection from an HTTP status
or error text.

## Demonstrate the verification gaps

With `VENICE_API_KEY` set and default policy, run these checks separately.
Each can send one encrypted test chat.

```sh
teep verify --model e2ee-glm-5-3-flash venice
teep verify --model e2ee-qwen-2-5-7b-p venice
```

GLM uses dstack. Qwen uses ACI compatibility. On Qwen, compare
`gateway_tee_reportdata_binding` and `aci_key_custody` with the failed
`aci_keyset_binding`. The first two checks cover the secp256k1 key used
for v1. The quote omits the digest needed to authenticate the advertised
X25519 key. Even when `e2ee_usable` passes, look for the four allowed
[session and response failures](../../attestation_gaps/aci_gateway.md#compatibility-session-and-receipt-evidence).
To observe them in the proxy, send a chat to
`venice:e2ee-qwen-2-5-7b-p`. Check the report for the two session
failures and the [dashboard counters](../../api_support.md#compatibility-response-checks)
for the two response failures.

## Discovery and verification

[Model discovery](../../../internal/provider/venice/models.go) lists entries
from `/api/v1/models` that advertise TEE attestation or E2EE. Teep rejects the whole list if the data array is missing or null, an entry cannot be decoded, or a model ID is empty, has surrounding whitespace or repeats. A listing does
not authenticate the model or its upstream alias. For `api.venice.ai`,
teep defaults to the [ten exact model IDs and upstream names](../../../internal/config/venice_routes.go)
from the [24 December 2026 catalog and route comparison](../../plans/venice_2026-12-24/README.md#route-comparison).
Teep accepts only the configured evidence format for each ID. Both formats
use `v1`. The unlisted Qwen 3.5 alias is outside the defaults.

To replace the entire list, add one table for each exact route. For example,
this configuration permits only the Qwen 2.5 route.

```toml
[providers.venice]
api_key_env = "VENICE_API_KEY"

[[providers.venice.routes]]
model = "e2ee-qwen-2-5-7b-p"
upstream_model = "qwen/qwen-2.5-7b-instruct"
protocol = "v1"
format = "aci/1"
```

Use `format = "dstack"` for a host quote or `format = "aci/1"` for a
gateway quote. Other HTTPS authorities require an explicit list. Review
the upstream name and evidence before adding or migrating a model.
Restart teep to replace the policy and discard cached authorizations.
An empty list, repeated model ID or unsupported protocol prevents startup.
An alias needs its own route even if it shares an upstream name.
Teep refuses an unlisted Venice model before it contacts Venice.
Chat, `/explore/attest` and report requests return HTTP 400 with
`unknown_model`. For a recognized Venice prefix, `/explore/infer` returns
HTTP 200 with `error` set to `HTTP 400` in the [Explore result](../../transport/README.md).

Both `serve` and `verify` require an exact match, including case, with
E2EE on or off. Teep requests `/api/v1/tee/attestation` with the model
and a fresh client nonce. It requires an ECDSA secp256k1 key. The quote
does not prove that the upstream ran the requested model. The local
mapping prevents the response from selecting a different verifier.

| Evidence | What the quote covers | What remains unverified |
| --- | --- | --- |
| dstack | The model VM and the address of its secp256k1 key with the client nonce | [OS measurements](../../attestation_gaps/dstack_integrity.md), [runtime compose changes](../../attestation_gaps/near_compose_manager.md) and [image provenance](../../attestation_gaps/near_image_provenance.md) have separate limits. |
| ACI/1 compatibility | The gateway VM and the same [address and nonce binding](../../../internal/provider/venice/reportdata.go) for the gateway key | The [gateway](../../attestation_gaps/aci_gateway.md) selects the inference host. The quote does not cover the full keyset. Teep receives no verified host session or signed chat receipt on this path. |

With E2EE enabled, chat and Explore share the report and key in one
authorization. A report query reads the current generation for the
configured authority. An explicit `authority` query is invalid. With
E2EE disabled, the proxy uses the report cache. With encryption enabled,
even an allowed REPORTDATA failure prevents key admission. The proxy
returns HTTP 502 without sending inference if it cannot authenticate the
key of an otherwise allowed report.

If attestation returns HTTP 429, the proxy blocks new attempts for
the affected entry for [30 to 60 seconds](../../transport/retries.md#venice-attestation-cooldown).
Other models can still verify independently. This scope does not
establish which requests share a quota at Venice.

The [authorization store](../../transport/README.md) identifies the
Venice key by configured authority and exact model. A key-only authorization
does not establish a TLS pin. The one-hour limit on reuse bounds the time
before a new verification. It cannot detect a [workload change](../../attestation_gaps/near_compose_manager.md#post-verification-deployments-are-invisible-to-check-once-verifiers)
while the authorization remains valid. The compatibility gateway can supply
an earlier expiry. Its quote does not authenticate that time.

For ACI, online verification requires [gateway TCB and revocation checks](../../attestation_gaps/aci_gateway.md)
against Intel PCS. The absence of an inference host quote does not exempt the gateway.

[Registry construction](../../../internal/provider/registry/registry.go) selects
the Venice chat encryptor for both formats. It uses secp256k1 ECDH and
AES-256-GCM. Only [chat completions](../../api_support.md#venice) are
available. Teep encrypts message content and decrypts streamed content.
Keep confidential data out of other fields. The relay terminates TLS and
can replace the client response key. Successful decryption cannot establish
who sent a response. Neither path proves [GPU location](../../attestation_gaps/gpu_cpu_binding.md)
or the [loaded weights](../../attestation_gaps/model_weights.md).

## Dstack evidence

The dstack route requires a compose manager even when the response omits
the launcher and manager evidence. Teep checks the manager quote, TCB,
nonce, measurements and signed action history. A missing source file or
a local build fails `compose_manager_actions`. The default policy enforces
this factor. The [December Qwen deployments](../../plans/venice_2026-12-24/README.md)
use a compose file with two local builds. The retained actions cannot
establish which [weights](../../attestation_gaps/model_weights.md) ran
or whether an operator changed the deployment after verification.

Teep verifies the auxiliary Ed25519 signature over the decoded OHTTP
configuration. The flat copy must be present and either null or equal to
the signed configuration. The response supplies its own verification key.
This check establishes consistency only. Teep has no OHTTP endpoint and
never uses this auxiliary key for chat.

## Policy and tests

[Measurement policy](../../measurement_allowlists.md) and
[report defaults](../../../internal/attestation/report.go) determine which
failures block requests. Dstack uses `VeniceDefaultAllowFail`, which permits
Sigstore lookup failure in addition to the common exceptions. ACI uses
`VeniceACIDefaultAllowFail`, which permits missing inference host evidence
and failures of both NVIDIA signature and client nonce checks. It also
allows [`aci_keyset_binding`](../../attestation_gaps/aci_gateway.md#aci-encryption-suites)
to fail. The proxy still requires the attested secp256k1 key for encryption.
An explicit `allow_fail` replaces the defaults for both formats. Omitting
`aci_keyset_binding` from that list blocks compatibility routes. A matching compose
digest alone cannot authenticate the publisher or images built at runtime.

The [December samples](../../plans/venice_2026-12-24/README.md) include two
full reports. The [dstack assessment](../../attestation_gaps/dstack_integrity.md#teep-status)
and [gateway assessment](../../attestation_gaps/aci_gateway.md#teep-status)
list their allowed failures. The [concurrent replay test](../../../internal/integration/venice_concurrent_formats_test.go)
checks binding selection and refusal when action sources are absent across models with the default encryption setting
and with an explicit proxy opt-out. Both modes use a private configuration
without API credentials. Replay restores recorded probe
results and cannot establish live forwarding.

The [December replay](../../../internal/integration/venice_december_test.go)
uses the default routes. Both positive cases require a recorded successful
encryption probe. The original GLM capture lacks the 56 source
responses for the signed action history. The enforced actions check fails
without them. The [supplemental archive](../../../internal/integration/testdata/venice_glm_sources.json.gz)
contains public GitHub responses for those exact commits and paths. With
their digests and services checked, the manager factors pass. The schema and
boot checks also pass. Four allowed failures remain for hardware, CPU
registration, CPU and GPU association and loaded weights.

The December Qwen 2.5 capture includes GPU evidence. Its signature, claims,
client nonce and NRAS checks pass. GPU location remains unverified. Compare
gateway identities only within the same key epoch. The November captures
have no GPU payload. The payload check fails and the dependent checks skip.

The [production client captures](../../plans/venice_2026-12-24/README.md#production-client-checks)
include the GLM sources and Qwen GPU evidence. Both probes passed.
Current replay reports four allowed failures for GLM and 21 for
Qwen, including the keyset, session and response failures. A successful
text completion does not establish tool support. In the [December chat
checks](../../plans/venice_2026-12-24/README.md#live-chat-results), GLM
returned no tool calls and Qwen returned HTTP 400 on all tool requests.

See [architecture](../../../README_ADVANCED.md), [transport and report caching](../../transport/README.md),
[retries](../../transport/retries.md), [redirects](../../transport/redirects.md),
[transport tests](../../transport/testing.md) and [sensitive data](../../sensitive_data.md).
