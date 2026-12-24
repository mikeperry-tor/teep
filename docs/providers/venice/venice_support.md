# Venice provider support

Configure `[providers.venice]` with `api_key_env = "VENICE_API_KEY"` or use
the [environment setup](../../../README.md). The default origin is
`https://api.venice.ai`. Both configurations enable E2EE by default.
With `e2ee = false`, the relay can read the entire chat over its TLS
connection. This setting controls proxy encryption. Standalone verification
can still send a synthetic encrypted chat to test the key.

Standalone verification sends at most one encrypted chat after it checks
the report and all replicas. The model echo must match and the quote must
bind the key. ACI also requires valid key custody and an unexpired keyset.
Teep checks the validity period of verified NRAS responses before sending.
A pending `e2ee_usable` result does not prevent its own probe. If the test
cannot run, an enforced `e2ee_usable` fails. Offline verification and replay
send no chat, even if a replay has no recorded result.

## Discovery and verification

[Model discovery](../../../internal/provider/venice/models.go) lists entries
from `/api/v1/models` that advertise TEE attestation or E2EE. A listing does
not authenticate the model or its upstream alias. Teep requests
`/api/v1/tee/attestation` with the model and a fresh client nonce.
The returned evidence determines which checks apply. A relay that selects
a different valid format can change which machine the client verifies.

| Evidence | What the quote covers | What remains unverified |
| --- | --- | --- |
| dstack | The model VM and the address of its secp256k1 key with the client nonce | [OS measurements](../../attestation_gaps/dstack_integrity.md), [runtime compose changes](../../attestation_gaps/near_compose_manager.md) and [image provenance](../../attestation_gaps/near_image_provenance.md) have separate limits. |
| ACI/1 compatibility | The gateway VM and the same [address and nonce binding](../../../internal/provider/venice/reportdata.go) for the gateway key | The [gateway](../../attestation_gaps/aci_gateway.md) selects the inference host. The quote does not cover the full keyset. Teep receives no verified host session or signed chat receipt on this path. |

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

## Policy and tests

[Measurement policy](../../measurement_allowlists.md) and
[report defaults](../../../internal/attestation/report.go) determine which
failures block requests. Dstack uses `VeniceDefaultAllowFail`, which permits
Sigstore lookup failure in addition to the common exceptions. ACI uses
`VeniceACIDefaultAllowFail`, which permits missing inference host evidence
and failures of both NVIDIA signature and client nonce checks. An explicit
`allow_fail` replaces the defaults for both formats. A matching compose
digest alone cannot authenticate the publisher or images built at runtime.

The [December samples](../../plans/venice_2026-12-24/README.md) include two
full reports. The [dstack assessment](../../attestation_gaps/dstack_integrity.md#teep-status)
and [gateway assessment](../../attestation_gaps/aci_gateway.md#teep-status)
list their allowed failures. The [concurrent replay test](../../../internal/integration/venice_concurrent_formats_test.go)
checks binding selection across models with the default encryption setting
and with an explicit proxy opt-out. Both modes use a private configuration
without API credentials. Replay restores recorded probe
results and cannot establish live forwarding.

See [architecture](../../../README_ADVANCED.md), [transport and report caching](../../transport/README.md),
[retries](../../transport/retries.md), [redirects](../../transport/redirects.md),
[transport tests](../../transport/testing.md) and [sensitive data](../../sensitive_data.md).
