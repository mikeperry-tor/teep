# TEE Proof — Technical Reference

Detailed cryptographic and attestation documentation for security engineers. For an overview, see [README.md](README.md).

For provider implementation and transport changes, see
[provider architecture and documentation](docs/providers/README.md) and the
[HTTP and TLS transport reference](docs/transport/README.md), including
[retry contracts](docs/transport/retries.md),
[redirect policy](docs/transport/redirects.md), and
[required transport tests](docs/transport/testing.md).

## Attestation Architecture

Most providers use Intel TDX for CPU attestation and NVIDIA confidential computing for GPU attestation. Tinfoil uses AMD SEV-SNP. Providers differ in how the secure channel between client and TEE is established.

### Venice AI (E2EE)

An explicit [Venice near-v4 route](docs/providers/venice/venice_support.md#sealed-chat-through-near)
encrypts the normalized chat body to an Ed25519 model key. The relay
TLS certificate has no quote binding.

By default, teep uses [Venice v1](docs/providers/venice/venice_support.md) for encrypted
chat. The TDX quote binds the client nonce and the address of the
secp256k1 key. The quote covers the model VM on dstack routes and the
[gateway](docs/attestation_gaps/aci_gateway.md) on ACI/1 compatibility
routes. The binding does not prove where the private key was generated
or who else holds a copy.

On Venice v1, teep uses a fresh ECDH key pair for each message and AES-256-GCM to
encrypt `messages[].content` (a string or serialized array). **Keep
confidential data out of tool arguments, reasoning fields and other
unprotected fields.** The relay can read those fields after TLS termination.

Venice v1 uses a separate session public key for response content.
The relay can substitute that key. Successful decryption does not
authenticate the sender. See [field coverage](docs/api_support.md#venice).

### NEAR AI Direct (TLS Pinning)

NEAR AI Direct establishes one indexed route per model and binds its TLS certificate to attestation. See the [routing and capture contract](docs/providers/near/near_attestation.md#neardirect-backend-selection) for configured origins, lifetime selection, and fresh attestation connections. The proxy:

1. Resolves the model's subdomain via `completions.near.ai/endpoints`.
2. Connects to the model-specific subdomain.
3. Fetches attestation on the same TLS connection.
4. Extracts `tls_cert_fingerprint` from the attestation response.
5. Verifies the server's TLS certificate SPKI matches the attested fingerprint.
6. Confirms the fingerprint is bound to the TDX REPORTDATA via `sha256(signing_address ‖ tls_cert_fingerprint)` in the first 32 bytes, with the nonce in bytes 32–64.
7. Sends the request through a pool scoped to the provider, authority, and attested SPKI. Every new connection authenticates that SPKI before request bytes are sent.

The report, transport identity, and required authenticated E2EE key form one cached authorization. Evidence expiration alone does not trigger renewal. HTTP/2 streams and reconnects reuse authorization within its attested scope. See the [transport contract](docs/transport/README.md#routes-and-authorizations) for admission checks, key failure classification, and approval withdrawal.

Both NEAR providers require `signing_algo=ed25519` for model REPORTDATA binding.
The signing address must contain the same 32 bytes as the validated Ed25519
public key; it is not a hash of that key. Teep compares the decoded values in
constant time before checking the address, TLS fingerprint, and nonce against
REPORTDATA. A substituted public key fails binding even when repeated response
fields agree. E2EE admission requires successful binding even if `allow_fail`
permits this factor to fail. The gateway's separate signing-address scheme is
unchanged.

NEAR responses use provider-specific typed envelopes with strict nested
decoding. Direct responses must repeat one complete model report consistently;
cloud responses must contain distinct gateway evidence and an unambiguous
model array. See the [NEAR parser contract](docs/providers/near/near_attestation.md) for field
validation, representation comparison, and schema-policy boundaries.

### NEAR AI Cloud (Gateway TLS Pinning)

NEAR AI Cloud routes all traffic through a single TEE-attested API gateway (`cloud-api.near.ai`) that itself runs in an Intel TDX enclave. The proxy:

1. Connects to `cloud-api.near.ai`.
2. Fetches attestation with `provider=near` on the same TLS connection. The response includes model and gateway attestation.
3. Verifies that the gateway TLS peer SPKI matches the reported fingerprint. Attestation authentication also requires successful gateway REPORTDATA binding, which is separately allowed to fail by default.
4. Verifies the gateway's own TDX quote, event log, and compose binding (Tier 4 factors). A gateway MRTD that is not in the allowlist fails `gateway_tee_measurement`; teep reports this failure and does not block the request by default.
5. Sends the request through the gateway SPKI pool with `X-Model-Pub-Key` from its cached authorization. TLS-only requests also require successful model-key binding. E2EE uses the same key for a fresh encryption session. New model backend scopes require full verification.

To use [sealed v4 chat](docs/api_support.md#nearcloud-sealed-chat) for
specific models, set `TEEP_CONFIG` to a TOML file with this section.

```toml
[providers.nearcloud]
api_key_env = "NEARAI_API_KEY"
e2ee = true
near_v4_models = ["Qwen/Qwen3-VL-30B-A3B-Instruct"]
```

Use exact upstream IDs without the `nearcloud:` prefix. The list applies
to both `serve` and `verify`. Omit it to keep v3 for all encrypted requests.
Teep rejects an empty list, duplicates, known non-chat models, disabled
E2EE or use on another provider. Teep checks model availability at request
time. A selected model can use only chat completions.

The gateway hint does not independently prove backend selection. See [NEAR routing and recovery limits](docs/providers/near/near_attestation.md#nearcloud-model-routing).

The gateway adds 15 verification factors (Tier 4) covering gateway nonce, TDX quote, cert chain, debug mode, measurement allowlists, REPORTDATA binding, compose binding, CPU registry, and event log integrity.

### NanoGPT (TLS, dStack or ACI/1 Format)

NanoGPT runs inference nodes using the dStack TEE framework, and forwards other models to the private-ai-gateway. The proxy:

1. Fetches attestation and inspects the JSON keys to determine the format. In dStack format, NanoGPT uses `signing_public_key` (not `signing_key`) and allows the event log to be either a JSON array or a JSON-encoded string (`eventLogFlexible`). An ACI/1 response (`api_version`) attests the private-ai-gateway and is parsed with the shared `internal/provider/aci` package.
2. Verifies the TDX quote and event log against the dStack measurement policy, or, for ACI/1, the gateway quote against the gateway policy shared with Venice and Phala Cloud.
3. Forwards the request over a standard TLS connection to `nano-gpt.com`.

E2EE is off by default for NanoGPT, so the request goes in plaintext over TLS to `nano-gpt.com`. With `e2ee = true`, for ACI/1 models, teep encrypts the message content with E2EE v2 of the private-ai-gateway (secp256k1 ECDH + AES-256-GCM, with field-bound associated data) to the gateway key that the gateway quote binds; dStack models fail closed while E2EE is enabled, and NanoGPT did not forward E2EE v2 on 2026-10-30. `nano-gpt.com` is not in the attested keyset: NanoGPT is an unattested hop in front of the gateway, which relays the encrypted content. See [NanoGPT provider support](docs/providers/nanogpt/nanogpt_support.md).

### Chutes (E2EE, Multi-Instance, ML-KEM-768)

Chutes runs multiple confidential compute instances per model. The proxy uses a two-step protocol:

1. **Discovery**: `GET /e2e/instances/{chute}` returns a list of available instances, each with an ML-KEM-768 public key and a one-time nonce.
2. **Evidence**: `GET /chutes/{chute}/evidence?nonce={hex}` returns the TDX quote and optional GPU evidence for the selected instance. The GPU evidence answers the SPDM requester nonce `sha256(nonce_hex + e2e_pubkey_base64)` over the client nonce, the value that REPORTDATA binds.
3. Verifies the TDX quote and REPORTDATA binding: `sha256(nonce_hex + e2e_pubkey_base64)` is placed in REPORTDATA.
4. Performs ML-KEM-768 key encapsulation to derive a shared secret.
5. Encrypts the request body with ChaCha20-Poly1305.
6. Derives a separate stream key from the ML-KEM ciphertext in `e2e_init` and decrypts each response chunk.

Nonces are managed by a pool per instance to avoid repeated evidence fetches on every request. Failed instances are tracked for failover across the multi-instance deployment.

### Phala Cloud (ACI/1 Gateway)

Phala Cloud serves its TEE models through the dstack private-ai-gateway. The proxy:

1. Sends requests to `tee.redpill.ai`, a TEE-only domain of the gateway, which routes only to verified TEE upstreams.
2. Fetches the gateway's ACI/1 report from `/v1/aci/attestation` with the client nonce and parses it strictly; any other format fails. The certificate key of the connection must equal the keyset TLS key for the host, and inference connections are pinned to that key.
3. Verifies the gateway TDX quote, event log and compose binding, and the ACI/1 §3.2 REPORTDATA: sha256 of a statement over the workload keyset digest and the client nonce. The quote therefore binds every keyset field.
4. Lists the attested sessions of the model's upstreams (ACI/1 §8), audits a bounded set of them (TDX quote, MRTD/MRSEAM, REPORTDATA, channel binding, GPU evidence, and for the Phala model CVM the compose binding and event log), and pins the sessions that pass on every request (`provider.aci_session_ids`, §5.3); the gateway serves the request only through one of them.
5. Requires each successful inference response to carry the verified `X-ACI-Keyset-Digest`; a response of another digest fails, and the next request verifies again (ACI/1 §5.2, §3.1).
6. Fetches the signed ACI receipt of each successful response over the pinned connection and verifies its signature, keyset, request and response hashes, and the pinned session it cites (ACI/1 §7, §9.3). A non-stream response reaches the client only after the receipt verifies.

Teep selects the E2EE suite from the authenticated keyset. A v2.1 entry requires X25519, a sealed request key and a MAC on each response object. A keyset with only known v2 suites uses secp256k1. The report carries no GPU evidence; the GPU factors are allowed to fail. See [Phala Cloud provider support](docs/providers/phalacloud/phalacloud_support.md).

### Tinfoil Cloud (EHBP via Router)

Tinfoil Cloud routes traffic through a model router at `inference.tinfoil.sh` that runs in an AMD SEV-SNP enclave. The proxy:

1. Fetches attestation from the router's `/enclave/attestation` endpoint with the model name and a client nonce.
2. Verifies the SEV-SNP attestation report: checks the AMD certificate chain, debug policy, REPORTDATA binding, and TCB version.
3. Extracts the HPKE X25519 public key from the attestation's `report_data.hpke_key`.
4. Optionally verifies Sigstore code measurements: fetches the DSSE bundle from the model's GitHub repo and compares the signed code measurement against the live enclave's SEV-SNP MEASUREMENT register.
5. Creates an EHBP session: generates an ephemeral X25519 keypair, encapsulates against the router's public key.
6. Encrypts the entire request body using AES-256-GCM with the derived shared secret, framed as chunked EHBP frames (`[4-byte length][AEAD ciphertext]`).
7. Sends the request with `Ehbp-Encapsulated-Key` header carrying the encapsulated key.
8. Decrypts the response using `Ehbp-Response-Nonce` header for key derivation.

The router decrypts, forwards to the per-model inference enclave internally, and re-encrypts the response. The EHBP key belongs to the router, not the per-model enclave.

### Tinfoil Direct (EHBP to Enclave)

Tinfoil Direct connects to per-model inference enclaves at `{model-slug}.inference.tinfoil.sh`. The proxy:

1. Resolves the model's enclave domain via the `/v1/models` discovery API.
2. Fetches attestation directly from the enclave.
3. Verifies the SEV-SNP report and Sigstore code measurements (same as Cloud).
4. The EHBP key belongs to the inference enclave itself — no router intermediary.
5. Encrypts and decrypts using the same EHBP protocol as Cloud.

This provides true end-to-end encryption: the shared secret is derived between the client and the inference enclave, with no intermediary capable of decryption.

## Provider Comparison

| Provider | Attestation | Channel Security | REPORTDATA Binding |
|----------|-------------|------------------|--------------------|
| Venice AI | [Sealed routes](docs/providers/venice/venice_support.md#sealed-chat-through-near) use NEAR gateway and model quotes. For v1, dstack: TDX + NVIDIA; ACI/1: gateway TDX, plus relayed upstream GPU evidence (absent from some responses) | Sealed chat or v1 message content only (secp256k1 ECDH + AES-256-GCM): dstack to the model enclave; ACI/1 to the gateway | Sealed chat binds Ed25519 addresses and the client nonce. For v1, dstack: the enclave key address and the client nonce; ACI/1: the gateway signing key address and the client nonce in the gateway quote |
| NEAR AI Direct | TDX + NVIDIA | TLS pinning (model subdomain) | `sha256(signing_address ‖ tls_fingerprint)` + nonce |
| NEAR AI Cloud | TDX + NVIDIA | TLS pinning (gateway) | `sha256(signing_address ‖ tls_fingerprint)` + nonce |
| NanoGPT | Chutes evidence relayed by NanoGPT: TDX + GPU evidence; dstack: TDX + NVIDIA; ACI/1: gateway TDX, plus relayed upstream GPU evidence | None (plaintext over TLS to NanoGPT). With `e2ee = true`, ACI/1 requires E2EE v2 (secp256k1) to the gateway; NanoGPT does not forward it, so no model is served | Chutes evidence: not verifiable (the relayed response carries no `e2e_pubkey`); dstack: the signing key address and the client nonce; ACI/1: the gateway signing key address and the client nonce in the gateway quote |
| Chutes | TDX + GPU evidence | E2EE (ML-KEM-768 + ChaCha20-Poly1305) | `sha256(nonce_hex + e2e_pubkey_base64)` |
| Phala Cloud | ACI/1 gateway TDX | E2EE v2.1 (X25519) or v2 (secp256k1) to the gateway | `sha256` of the ACI/1 statement over the keyset digest and the nonce, in the gateway quote |
| Tinfoil Cloud | SEV-SNP | E2EE (HPKE X25519 + AES-256-GCM) | `sha256(algorithm URI ‖ nonce ‖ sha256(crypto_material) ‖ sha256(device_evidence))` in REPORTDATA[0:32], zeros in [32:64]; `crypto_material` holds the HPKE key and the TLS key fingerprint |
| Tinfoil Direct (disabled since 2026-11-12) | SEV-SNP | E2EE (HPKE X25519 + AES-256-GCM) | `sha256(algorithm URI ‖ nonce ‖ sha256(crypto_material) ‖ sha256(device_evidence))` in REPORTDATA[0:32], zeros in [32:64]; `crypto_material` holds the HPKE key and the TLS key fingerprint |

For Venice v1 and NanoGPT dstack and gateway quotes, teep checks the
last 20 bytes of Keccak-256 of the uncompressed secp256k1 public key
without its `04` prefix at REPORTDATA offsets 0–19. It checks the client
nonce at offsets 32–63.

## Verification Factor Reference

Each factor produces PASS, FAIL, or SKIP. Factors marked `[ENFORCED]` cause the proxy to refuse requests when they fail. Run `teep help <factor>` for a detailed explanation of any individual factor.

### Tier 1: Core Attestation

| # | Factor | Description |
|---|--------|-------------|
| 1 | `nonce_match` | Compares the response nonce with the client nonce. Chutes fails this check for an absent echo or a nonce supplied only by an unverified body. Check tee_reportdata_binding for Chutes freshness. An echo alone cannot prove freshness. ACI compatibility routes use the same echo for both nonce checks. A missing or mismatched ACI echo fails even if gateway_tee_reportdata_binding passes. Venice ACI enforces both echoes by default. NanoGPT ACI and Phala Cloud allow both to fail. |
| 2 | `tee_quote_present` | Checks for a TDX quote or SEV-SNP report. Separate factors check its structure, certificate chain and signature. |
| 3 | `tee_quote_structure` | Checks that teep can parse an Intel TDX quote (QuoteV4 or QuoteV5) or an AMD SEV-SNP report. |
| 4 | `tee_cert_chain` | Checks the certificate chain against the Intel or AMD root. Offline mode skips AMD verification that requires the AMD Key Distribution Service. |
| 5 | `tee_quote_signature` | Checks the signature on the TDX quote or SEV-SNP report. Offline mode skips the SEV-SNP signature check. |
| 6 | `tee_debug_disabled` | Checks that the TDX attributes or SEV-SNP guest policy disable debugging. Debug mode can expose guest memory to the host. |
| 7 | `tee_measurement` | Checks configured TDX MRSEAM and MRTD allowlists or the SEV-SNP launch measurement. Without measurement policy teep skips the allowlist check. For Tinfoil Direct, teep checks the launch measurement against the Sigstore predicate. NEAR Cloud and NEAR Direct allow this factor to fail by default because a dstack update can change the measurements. |
| 8 | `tee_hardware_config` | Checks TDX RTMR0 against the configured hardware allowlist. Without that list teep skips the TDX check. For SEV-SNP, guest policy must allow SMT and disable debug, the migration agent and single-socket mode. Firmware build and version must meet the minimums. |
| 9 | `tee_boot_config` | RTMR[1] and RTMR[2] match the boot config allowlists. Skipped when no allowlist is configured. Not applicable to SEV-SNP, whose launch measurement (`tee_measurement`) covers the boot. |
| 10 | `signing_key_present` | Enclave ECDH public key present in response. Required for E2EE key exchange. |
| 11 | `response_schema` | Attestation response JSON matches expected schema (no unknown or missing fields). |

On AMD SEV-SNP, a failed certificate retrieval and a rejected certificate or report fail the same factors with different details. [AMD certificate retrieval](docs/providers/tinfoil/tinfoil_support.md#amd-certificate-retrieval) describes the two classes.

### Tier 2: Binding & Crypto

| # | Factor | Description |
|---|--------|-------------|
| 12 | `tee_reportdata_binding` | REPORTDATA cryptographically binds enclave public key to TDX quote. Without this, an attacker can substitute the key while leaving the quote intact, so the client encrypts to the attacker. |
| 13 | `intel_pcs_collateral` | Intel PCS collateral (TCB info, CRLs) fetched for TCB currency check. Skipped in `--offline` mode. |
| 14 | `tee_tcb_current` | Only `UpToDate` passes for TDX. `SWHardeningNeeded` fails. SEV-SNP requires minimum firmware and microcode versions. |
| 15 | `tee_tcb_not_revoked` | For TDX, `Revoked` fails. An empty Intel PCS status skips the check. SEV-SNP repeats the minimum version check without checking the AMD revocation list. |
| 16 | `nvidia_payload_present` | The attestation response has an NVIDIA payload or GPU evidence. Nothing is verified here. |
| 17 | `nvidia_signature` | Each GPU's certificate chain verifies to the pinned NVIDIA root and its SPDM ECDSA P-384 signature covers the expected requester nonce (EAT payload or direct SPDM evidence). Venice ACI/1 allows failure by default. GPU evidence varies by response. |
| 18 | `nvidia_claims` | NVIDIA EAT: the top-level nonce matches the client nonce and the evidence verified; fails otherwise; not applicable to direct SPDM evidence, which carries no claims. Architecture, GPU count, driver version and confidential computing mode are not checked. |
| 19 | `nvidia_nonce_client_bound` | Nonce in NVIDIA EAT payload matches submitted nonce. Proves GPU attestation is fresh. Venice ACI/1 allows failure by default. GPU evidence varies by response. |
| 20 | `nvidia_nras_verified` | NVIDIA NRAS RIM measurement comparison passed. Complements local SPDM verification by checking firmware hashes against NVIDIA's Reference Integrity Manifest. Skipped in `--offline` mode. |
| 21 | `e2ee_capable` | Teep checks the public key for the selected protocol. Canonical ACI v2.1 requires a valid X25519 key in the verified keyset. |
| 22 | `e2ee_usable` | Standalone verification can send a probe. In `serve`, teep checks user traffic. A cached success cannot replace the [check on each response](docs/transport/README.md). |
| 23 | `aci_key_custody` | Teep checks the keyset digest, signing key membership and expiry within 365 days. It checks the KMS signatures against an accepted root and the measured application ID. For v2.1 this includes the secp256k1 counterpart of the X25519 role. See `aci_x25519_derivation`. |
| 24 | `aci_backend_named` | ACI/1: attested evidence binds a backend for the requested model; no ACI/1 evidence does today, so it fails, allowed by default, and names any provider-asserted model and upstream model. |
| 25 | `aci_session_verified` | Phala Cloud ACI/1: teep fetches a bounded set of the attested sessions behind the model (ACI/1 §8) and audits the evidence of each: the TDX quote and its TCB, MRTD and MRSEAM, the REPORTDATA binding to the session nonce, the channel binding, the GPU evidence verified locally (a NEAR AI gateway session has none; see `aci_session_host_attested`), and for the Phala model CVM and the NEAR AI gateway the compose binding and the event-log replay. Each request pins the sessions that pass (`provider.aci_session_ids`, ACI/1 §5.3); the gateway refuses a request that none of them can serve (`session_not_accepted`), and teep then verifies again. Venice and NanoGPT [compatibility routes](docs/attestation_gaps/aci_gateway.md#compatibility-session-and-receipt-evidence) lack verified sessions and allow this failure. |
| 26 | `aci_session_host_attested` | Phala Cloud ACI/1: passes when the evidence of every pinned session covers the model host that serves the request. The evidence of a NEAR AI gateway session (`private-ai-verifier/near-ai-gateway/v1`) covers that gateway, which forwards the request to a model host that no evidence covers, and has no GPU evidence; teep pins such a session only when the session list holds no session of a model host; a model host session that teep refuses blocks the model. Allowed to fail by default for Phala Cloud, so the report states the gap. Skipped when no session is pinned. Venice and NanoGPT [compatibility routes](docs/attestation_gaps/aci_gateway.md#compatibility-session-and-receipt-evidence) lack session evidence for the host and allow this failure. |
| 27 | `aci_receipt_verified` | Phala Cloud requires a [signed receipt](docs/providers/phalacloud/phalacloud_support.md#receipts). Once `teep verify` accepts the probe response headers, it checks the receipt even if the stream fails. Without accepted headers the check stays deferred. Replay keeps failures and defers recorded passes. `teep serve` checks each successful response separately. Venice and NanoGPT [compatibility routes](docs/attestation_gaps/aci_gateway.md#compatibility-session-and-receipt-evidence) lack verified receipts and allow this failure. |
| 28 | `aci_request_transformation_verified` | Phala Cloud allows this factor to fail. Teep checks whether the signed final request hash matches the request with only the session pin removed. See [receipts](docs/providers/phalacloud/phalacloud_support.md#receipts). Venice and NanoGPT [compatibility routes](docs/attestation_gaps/aci_gateway.md#compatibility-session-and-receipt-evidence) lack a signed forwarded request hash and allow this failure. |
| 29 | `aci_x25519_derivation` | Phala Cloud allows this failure for ACI v2.1. The KMS signs a secp256k1 counterpart, leaving [X25519 derivation](docs/attestation_gaps/dstack_kms_key_custody.md#aci-x25519-custody) unproven. |
| 30 | `aci_keyset_binding` | The gateway quote binds the complete workload keyset digest and client nonce. Phala Cloud requires this check. Venice and NanoGPT allow its failure on [ACI compatibility routes](docs/attestation_gaps/aci_gateway.md#aci-encryption-suites). |

### Tier 3: Supply Chain & Channel Integrity

| # | Factor | Description |
|---|--------|-------------|
| 31 | `tls_key_binding` | TLS certificate public key matches attestation document. Without this, a MITM at the provider's load balancer can intercept traffic. |
| 32 | `cpu_gpu_chain` | This factor passes only if the Tinfoil verifier confirms that CPU REPORTDATA binds the GPU evidence hash. The verifier rejects all device evidence items, so no supported route passes. Even when tee_reportdata_binding and nvidia_nonce_client_bound authenticate the same client nonce, that nonce proves neither a joint request nor that the CPU and GPU are on the same machine. See [CPU and GPU binding](docs/attestation_gaps/gpu_cpu_binding.md). |
| 33 | `nvswitch_binding` | NVSwitch fabric evidence hash verified in REPORTDATA. On multi-GPU NVLink nodes, authenticates the inter-GPU communication fabric. Skips when topology does not use NVSwitch. |
| 34 | `measured_model_weights` | Attestation includes hashes of model weight files. Without this, a compromised provider could load a backdoored model. |
| 35 | `build_transparency_log` | Checks retrieved component provenance and transparency evidence under provider policy. A pass does not establish a source audit or coverage of every image; see [teep publisher-verification defect](docs/providers/near/near_attestation.md#teep-publisher-verification-defect). |
| 36 | `component_recognition` | Checks whether attested supply-chain components (compose image repositories and model or gateway tier membership, or Tinfoil Sigstore deployment repositories) are known for this provider and role. Allowed to fail by default so repository renames and inventory drift stay visible without weakening signature enforcement. |
| 37 | `provider_signer_recognition` | Checks whether the signer identity matches provider policy (first-party provider builders and approved third-party signers). Unconstrained Sigstore presence does not satisfy this factor. For compose images, the certificate chain can remain unverified. |
| 38 | `component_signature_recognition` | Checks whether signer evidence matches component policy (Fulcio OIDC issuer, workflow identity, source repository, key fingerprint, or Tinfoil Sigstore DSSE repository policy). Some policies permit missing signatures. |
| 39 | `cpu_id_registry` | CPU PPID verified against the Proof of Cloud registry — a vendor-neutral, append-only log of hardware identities verified by alliance members. Uses threshold multisig across Secret Labs, Nillion, and iEx.ec; teep asks all three but does not verify the JWT signature (#267). When fewer answer, teep cannot ask for the registration, and the factor is reported as SKIP (FAIL when it is enforced), with the number that answered first, then the error from each peer that failed. |
| 40 | `compose_binding` | `sha256(app_compose)` matches TDX MRConfigID (encoded as `0x01 + sha256`). Binds the docker-compose deployment manifest to hardware attestation. `app_compose` must be a JSON object without a duplicate member or a member that differs from a defined one only in letter case, so that teep reads the `docker_compose_file` that dstack runs. |
| 41 | `sigstore_verification` | Reports [direct Rekor matches and image index matches](#supply-chain-evidence-and-policy) for compose images. Both NEAR providers and Venice dstack allow this factor to fail by default. This exception applies beyond the affected launcher image. See [affected models and prior GLM evidence](docs/attestation_gaps/near_image_provenance.md#scope-and-evidence). |
| 42 | `sigstore_code_verified` | Tinfoil-specific: Sigstore DSSE bundle code measurements match live enclave's SEV-SNP MEASUREMENT or TDX RTMRs. Skipped for non-Tinfoil providers. |
| 43 | `event_log_integrity` | TDX event log replayed: `RTMR_new = SHA384(RTMR_old ‖ digest)` starting from 48 zero bytes. All 4 replayed RTMRs match quote. Proves the log is authentic and complete. |
| 44 | `compose_manager_quote` | Teep requires compose-manager checks for NEAR and Venice dstack. It also checks supplied manager evidence or a verified model compose manifest that lists nearaidev/compose-manager-launcher. The manager can start services after boot, outside the initial compose measurements. Teep checks both TDX quotes for valid Intel chains, signatures and disabled debug mode. MRTD, MRSEAM, MRSIGNERSEAM, MRCONFIGID, MROWNER, MROWNERCONFIG, RTMR0-3, TD_ATTRIBUTES, XFAM and TEE_TCB_SVN must match. Manager REPORTDATA must contain the SHA-256 digest of the canonical action log followed by the client nonce. Equal measurements cannot prove a single TD because the host supplies the seed for the dstack instance ID. |
| 45 | `compose_manager_tcb` | Teep requires compose-manager checks for NEAR and Venice dstack. It also checks supplied manager evidence or a verified model compose manifest that lists nearaidev/compose-manager-launcher. Teep requires UpToDate status from Intel PCS for the manager quote. Offline mode skips this check. |
| 46 | `compose_manager_actions` | Teep requires compose-manager checks for NEAR and Venice dstack. It also checks supplied manager evidence or a verified model compose manifest that lists nearaidev/compose-manager-launcher. Teep checks each compose_stage and compose_up file against its logged digest at the specified commit in nearai/cvm-compose-files. Each service must pin its image by digest. Builds, extends, include, interpolated images and unknown actions fail. Each compose_manager_started image must pin nearaidev/compose-manager by digest. A file that teep cannot verify fails the check, including offline. Venice v1 dstack enforces this factor by default. NearDirect, NearCloud and Venice sealed chat allow it to fail by default. GitHub can serve a fork commit, so a match cannot prove publication by NEAR. The check omits service commands, entrypoints, mounts, privileges and image repositories. Other callers of dstack GetQuote in the TD can also bind an action log. See [NEAR compose-manager deployments](docs/attestation_gaps/near_compose_manager.md). |

### Tier 4: Gateway Attestation

Teep verifies the gateway for [Venice sealed chat](docs/providers/venice/venice_support.md#sealed-chat-through-near)
with separate Intel TDX quotes for the gateway and model instances.
The default policy allows a failed gateway REPORTDATA binding. The
model key binding must pass on every instance before teep can encrypt.

Other providers and routes with gateway evidence include
`nearcloud` (`cloud-api.near.ai`, Intel TDX), `tinfoil_v3_cloud`
(`inference.tinfoil.sh`, AMD SEV-SNP), and the ACI/1 models of Venice, Phala
Cloud, and NanoGPT (`private-ai-gateway`, Intel TDX). For `tinfoil_v3_cloud`,
Venice ACI/1, and NanoGPT ACI/1, this tier carries the only CPU attestation
there is — the machine serving inference exposes none, and the core `tee_*`
factors state that. For Phala Cloud ACI/1, the gateway report carries no
backend quote (so the core `tee_*` factors fail), while teep separately audits
attested upstream sessions under `aci_session_verified` and
`aci_session_host_attested`.

| # | Factor | Description |
|---|--------|-------------|
| 47 | `gateway_nonce_match` | Compares the gateway echo with the client nonce. NEAR Cloud and Venice sealed chat check separate model and gateway echoes of one client nonce. An echo alone cannot prove freshness. ACI compatibility routes use the same echo for both nonce checks. A missing or mismatched ACI echo fails even if gateway_tee_reportdata_binding passes. Venice ACI enforces both echoes by default. NanoGPT ACI and Phala Cloud allow both to fail. |
| 48 | `gateway_tee_quote_present` | Checks for a TDX quote or SEV-SNP report. Separate factors check its structure, certificate chain and signature. |
| 49 | `gateway_tee_quote_structure` | Checks that teep can parse an Intel TDX quote (QuoteV4 or QuoteV5) or an AMD SEV-SNP report. |
| 50 | `gateway_tee_cert_chain` | Checks the certificate chain against the Intel or AMD root. Offline mode skips AMD verification that requires the AMD Key Distribution Service. |
| 51 | `gateway_tee_quote_signature` | Checks the signature on the TDX quote or SEV-SNP report. Offline mode skips the SEV-SNP signature check. |
| 52 | `gateway_tee_debug_disabled` | Checks that the TDX attributes or SEV-SNP guest policy disable debugging. Debug mode can expose guest memory to the host. |
| 53 | `gateway_tee_measurement` | Checks configured TDX MRSEAM and MRTD allowlists. Without either list teep skips this TDX check. For Tinfoil Cloud, teep compares the SEV-SNP launch measurement with the router reference and applies any configured measurement pin. NEAR Cloud and the ACI routes of Venice, Phala Cloud and NanoGPT allow this factor to fail by default. |
| 54 | `gateway_tee_hardware_config` | Checks TDX RTMR0 against the configured hardware allowlist. Without that list teep skips the TDX check. For SEV-SNP, guest policy must allow SMT and disable debug, the migration agent and single-socket mode. Firmware build and version must meet the minimums. |
| 55 | `gateway_tee_boot_config` | Gateway RTMR[1] and RTMR[2] match the boot config allowlists. Not applicable to an SEV-SNP gateway, whose launch measurement (`gateway_tee_measurement`) covers the boot. |
| 56 | `gateway_tee_reportdata_binding` | NEAR Cloud binds the SHA-256 digest of the signing address and TLS fingerprint followed by the client nonce. Venice sealed chat binds the gateway Ed25519 address followed by the client nonce. Venice and NanoGPT ACI compatibility routes bind the secp256k1 address and nonce. They do not bind the relay TLS key. Phala Cloud binds the SHA-256 digest of the canonical ACI statement over the keyset digest and nonce. Tinfoil Cloud binds the algorithm, nonce and hashes of the endorsed crypto_material and device_evidence sections, including the HPKE key. |
| 57 | `gateway_compose_binding` | Gateway TDX MRConfigID binds `sha256(app_compose)`: version 1 holds it, and version 3 holds the dstack launch document that contains it. The `app_compose` rules of `compose_binding` apply. When `gateway_compose_hash_allow` is set for the provider, the hash must also be in that list. When `gateway_compose_template_allow`, `gateway_launcher_digest_allow` and `gateway_min_commit` are set, the compose must also pass the [template rule](docs/measurement_allowlists.md#gateway-policy). With either policy set, an SEV-SNP gateway fails. Enforced for Venice, Phala Cloud, and NanoGPT ACI/1 — the gateway publishes its manifest with digest-pinned images. |
| 58 | `gateway_cpu_id_registry` | Gateway CPU PPID verified against the Proof of Cloud registry. |
| 59 | `gateway_event_log_integrity` | Gateway event log replayed; all 4 RTMRs match the gateway TDX quote. |
| 60 | `gateway_tee_tcb_current` | Gateway TCB SVN meets minimum threshold (SEV-SNP; TDX defers to Intel PCS collateral). |
| 61 | `gateway_tee_tcb_not_revoked` | Same check as `gateway_tee_tcb_current` for an SEV-SNP gateway; teep does not read the AMD CRL, so this factor does not test revocation. TDX defers to Intel PCS collateral. |

### Unverified evidence

In addition to the 61 configurable factors, `teep help factors` lists
`evidence_verified` as entry 62. [Report construction](internal/attestation/report.go)
adds this failure when required evidence lacks a verification result.
For example, an encrypted canonical ACI route that requires v2.1 must
have an authenticated v2.1 key. Allowing `aci_keyset_binding` to fail
cannot supply that key or waive `evidence_verified`.

## Published Results: "Not yet handled by TEE Proof"

"Not yet handled by TEE Proof" is the state of a published result that teep
could not verify, in one of these cases:

- The reason is in teep. For example, teep does not implement a check, a list
  in teep is not updated, or teep did not run the E2EE probe. The probe also
  does not run for some refused results: the result stays refused, and the
  label is the cause of the missing E2EE result.
- The cause is not decided: it can be in teep or at the provider.

The label does not say that the provider passed or failed, and it is not a
refusal of the provider. It is also not a factor result: each factor stays
PASS, FAIL or SKIP, and teep still blocks requests when an enforced factor
fails. The label is applied to a result when it is published from captures;
teep prints factor results only.

## Supply-chain evidence and policy

Each image policy needs a unique, nonempty repository name. Startup
validation and lookup trim surrounding whitespace and ignore case.
Use one entry with both tier flags if the same policy applies to the
model and gateway. A provider with no supply chain surface must omit
image and organization signer rules. Startup rejects unknown policy modes.

Supply-chain checks establish different properties. An allowed repository name
identifies a permitted component; it does not authenticate an image. For dstack compose evidence, [compose binding](internal/attestation/compose.go)
verifies `app_compose` against the quote's MRCONFIGID: `VerifyComposeBinding` (v1)
compares MRCONFIGID with `0x01 || sha256(app_compose)`.
`VerifyGatewayComposeBinding` (gateway CVM) and `VerifyModelCVMComposeBinding`
(attested sessions of Phala Cloud) accept v1 and v3. For v3 they compare MRCONFIGID with
`0x03 || sha256("dstack-mr-config-v3:\0" || document)` where the document is built
from `app_compose` and RTMR3 events. This binds the manifest to the attested
environment. A digest
in that manifest identifies image bytes; a mutable tag alone does not. Neither
form of compose binding establishes a publisher signature or a source audit.

The [component policy and evaluators](internal/attestation/report.go) distinguish:

- `ComposeBindingOnly`: no Sigstore provenance is required for that component.
  Digest-pinned compose evidence supplies the image reference; tag-only manifests
  provide a weaker configuration binding. Do not interpret this policy as image
  signature verification.
- `SigstorePresent`: evaluate transparency evidence, including Rekor signed-entry
  timestamps and inclusion proofs in the provenance path. A configured signing-key
  fingerprint adds an identity constraint; this category does not imply the same
  workflow/source identity checks as `FulcioSigned`.
- `FulcioSigned`: check Fulcio certificate presence, configured OIDC issuer and
  workflow identity, and allowed source repository, together with the applicable
  transparency checks. Some policy entries explicitly set `NoDSSE`, which omits
  the DSSE signature-error check. Such entries must not be described as providing
  that additional signature guarantee.

For `sigstore_verification`, teep counts each repository and digest pair
once. A direct match means that Rekor returned entries for the digest in
the compose manifest. If that search returns no entries and the policy
names a signer, teep can check a [containing image index](docs/providers/near/near_attestation.md#supply-chain-image-index-and-platform-manifest).
An index match means the index lists the digest as its only Linux amd64
image and the index entry meets the repository policy. Teep reports
these matches separately and omits compose-only images from both counts.
Neither count establishes a publisher signature.

Teep requires a [Rekor search](internal/attestation/rekor.go) to return
an array of identifiers. Each must contain 64 or 80 hexadecimal digits,
as specified by [Rekor v1](https://github.com/sigstore/rekor/blob/v1.5.2/openapi.yaml#L49-L57).
Only an empty array counts as a search with no matches. A malformed
response fails the lookup before entry retrieval or image index discovery.

An empty Rekor search and an HTTP error have distinct diagnostics.
[Rekor](internal/attestation/rekor.go), [NRAS and JWKS](internal/attestation/nvidia.go)
and [Proof of Cloud](internal/attestation/poc.go) use the same
[response reader](internal/attestation/http_response.go). For a non-200
response it retains the status code and omits the body. Proof of Cloud
interprets HTTP 403 as an unregistered machine. Per-GPU NRAS error
diagnostics can include a numeric error code. Teep omits upstream error
messages and descriptions. The per-GPU claims are unverified diagnostics.
If teep cannot verify index coverage, the report includes the cause. A
failed lookup cannot establish that no matching index exists.

Repository recognition, signer recognition, transparency, and attested measurement
matching have separate outcomes. Read factor details and effective policy together:
a pass with compose-only exceptions is not a claim that every component is signed,
and an allowed failure remains a failure. Current factor defaults live in [the attestation implementation](internal/attestation/report.go)
and [config validation](internal/config/config.go), supply-chain policies live in
`internal/provider/*/policy.go`, and measurement allowlists live in
[provider defaults](internal/defaults/defaults.go); avoid treating a copied list
of factor names as the policy specification.

Provider evidence determines the scope of these checks:

| Provider | Supply-chain scope and implementation |
| --- | --- |
| NearDirect | Model-tier compose and component policy. See [policy](internal/provider/neardirect/policy.go) and [NEAR reference](docs/providers/near/near_attestation.md). |
| NearCloud | Extends the model policy with gateway components. Model and gateway compose bindings remain separate even when digest retrievals are shared. See [policy](internal/provider/nearcloud/policy.go) and [NEAR reference](docs/providers/near/near_attestation.md). |
| Venice | Sealed chat uses the NEAR Cloud supply chain policy. The v1 policy includes `neardirect.SupplyChainPolicy()` for dstack evidence and `aci.GatewayImages()` (`ComposeBindingOnly`) for ACI/1 in [policy](internal/provider/venice/policy.go); ACI/1 responses attest only the gateway, not model-host software (see [ACI/1 trust boundaries](docs/attestation_gaps/aci_gateway.md)). |
| Tinfoil | Signed release evidence and measurement matching use the Tinfoil pathway. Cloud authenticates the router (`tinfoil_v3_direct` is currently disabled). See [policy](internal/provider/tinfoil/policy.go) and [Tinfoil reference](docs/providers/tinfoil/tinfoil_support.md). |
| NanoGPT | Uses `ComposeBindingOnly` for dStack model-tier images (tag-based references do not establish immutable image identity) and ACI/1 `private-ai-gateway` images (`aci.GatewayImages()`). See [policy](internal/provider/nanogpt/policy.go) and [NanoGPT reference](docs/providers/nanogpt/nanogpt_support.md). |
| Chutes | Uses `NoSupplyChainPolicy()` in [proxy](internal/proxy/proxy.go) and [verify](internal/verify/factory.go), so teep performs no client-verified image provenance check for Chutes (see [sek8s evidence limitations](docs/attestation_gaps/sek8s_integrity.md)). |
| PhalaCloud | Uses `ComposeBindingOnly` for ACI/1 `private-ai-gateway` components (`aci.GatewayImages()`) with no model-tier images. See [policy](internal/provider/phalacloud/policy.go) and [Phala Cloud reference](docs/providers/phalacloud/phalacloud_support.md). |

Provider construction requires a real policy or the explicit
`NoSupplyChainPolicy()` sentinel. A missing policy is not interchangeable with that
sentinel. Supply-chain policies are defined in Go per provider with no TOML
configuration schema. Measurement allowlists are a separate trust input; see
[measurement policy and provenance](docs/measurement_allowlists.md).

These checks supply admission results. Their reuse follows the
[transport authorization contract](docs/transport/README.md), which separates
HTTP/2 connection reuse from authorization lifetime and publishes authenticated
identity, encryption key, and report together for migrated providers. Other
providers retain their own runtime behavior until migrated. Proposed portable
persistence and operator decisions are specified in the
[cache plan](docs/plans/supply_chain_caching.md), not assumed to be implemented here.

## TOML Configuration

Config file path is set via `TEEP_CONFIG`. File should have `0600` permissions — teep warns on startup if it is group- or world-readable.

### Local Access Controls

Teep listens for HTTP on loopback by default. For remote clients, use a
protected connection such as a TLS reverse proxy on the same host. Keep
the HTTP listener on loopback to protect the local API key and prompts
in transit between hosts.

Use lowercase ASCII field names in all TOML tables.
Teep rejects other spellings and empty access settings at startup.
Before updating an existing file, `--update-config` and `--config-out`
check its access settings. They preserve environment variable references
without resolving them in the output file. `--config-out` reads settings
from the destination. A new file inherits no settings from `$TEEP_CONFIG`.

```toml
# Optional local API key for inference endpoints (mutually exclusive with api_key).
# Overridden by TEEP_API_KEY. Clients send: Authorization: Bearer <key>
api_key_env = "TEEP_API_KEY"

# Optional Host header allowlist enforced on all routes (overridden by TEEP_ALLOWED_HOSTS).
# Matches host or host:port exactly (case-insensitive hostname, bracketed IPv6).
allowed_hosts = ["localhost:8337", "127.0.0.1:8337", "teep.example.com"]
```

- `api_key` / `api_key_env` / `TEEP_API_KEY`: protects all `/v1/*` inference `POST` endpoints and `POST /explore/infer` from any caller (browsers, DNS rebinding, other local processes, or network clients) that does not send a single valid `Authorization: Bearer <key>` header (the `Bearer` scheme name is matched case-insensitively per RFC 7235 §2.1). Unauthorized requests receive HTTP `401 Unauthorized` with `WWW-Authenticate: Bearer`. Monitoring and metadata routes (`/`, `/health`, `/events`, `/metrics`, `/v1/`, `/v1/models`, `/v1/tee/report`, `/explore`, `/explore/attest`) remain accessible without the key. When a local API key is configured, the `/explore` web page's inference button receives `401` because the page does not embed the key. Note that `teep verify` also loads `$TEEP_CONFIG`, so an `api_key_env` reference must be set in the environment (or overridden by `TEEP_API_KEY`) when sharing a config file.
- `allowed_hosts` / `TEEP_ALLOWED_HOSTS`: enforced on every route (including monitoring, metadata, and unmatched paths) to stop DNS rebinding attacks. Go's HTTP server can reject a missing or malformed `Host` header with HTTP `400 Bad Request` before teep handles the request. If the request reaches teep, a missing, malformed, or unlisted host results in HTTP `403 Forbidden`. Include `:port` when clients send a port (such as `localhost:8337`), or omit the port for default HTTP/HTTPS ports (`teep.example.com`).
- Built-in cross-origin protection (`http.CrossOriginProtection`): always enabled on the proxy server. It blocks cross-site browser state-changing requests (such as `POST` with `Sec-Fetch-Site: cross-site` or a foreign `Origin`) with HTTP `403 Forbidden` across all routes — stopping malicious web pages from triggering blind inference billing or `POST /explore/attest` fetches. Safe methods (`GET`, `HEAD`, `OPTIONS`), same-origin `/explore` requests, and non-browser clients (CLI tools, SDKs, reverse proxies) without browser headers are allowed.
- Why these three controls work together:
  - Built-in cross-origin protection stops direct cross-site browser `POST` requests, but cannot stop DNS rebinding (where a rebound domain appears `same-origin` to the browser).
  - `allowed_hosts` rejects requests to unlisted hosts on every route. For an allowed host, cross-site browser requests can still reach monitoring routes such as `GET /health`. The host check does not authenticate callers.
  - `api_key` restricts inference to callers holding the key (including local processes and network clients).
- Startup warnings (`teep serve`):
  - On loopback listen addresses (`127.0.0.1`, `[::1]`): `teep serve` logs a `WARN` if neither a local API key nor `allowed_hosts` is configured.
  - On non-loopback listen addresses (such as `0.0.0.0:8337` via `TEEP_LISTEN_ADDR`): `teep serve` logs a `WARN` unless **both** a local API key and `allowed_hosts` are configured.

```toml
[providers.venice]
base_url = "https://api.venice.ai"
api_key_env = "VENICE_API_KEY"
e2ee = true

[providers.neardirect]
base_url = "https://completions.near.ai"
api_key_env = "NEARAI_API_KEY"
e2ee = false

[providers.nearcloud]
base_url = "https://cloud-api.near.ai"
api_key_env = "NEARAI_API_KEY"
e2ee = false

[providers.nanogpt]
base_url = "https://nano-gpt.com/api"
api_key_env = "NANOGPT_API_KEY"
e2ee = false

[providers.tinfoil_v3_cloud]
base_url = "https://inference.tinfoil.sh"
api_key_env = "TINFOIL_API_KEY"
e2ee = true
```

Set global `allow_fail` either at the top level or in `[policy]`.
Teep rejects files that define it in both places, even if one list is empty.
To override it for one provider, put `allow_fail` in `[providers.NAME]`.
Teep rejects it in `[providers.NAME.policy]`. An explicit empty list
requires all factors to pass at that scope.

### Measurement Allowlists

Optional allowlists restrict which TDX measurements Teep accepts. Each
value has 96 hexadecimal digits (SHA-384). The `0x` prefix is optional.

```toml
[policy]
# VM image measurement — SHA-384 of initial TD image
mrtd_allow = [
  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
]

# Intel SEAM module measurement
mrseam_allow = [
  "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
]

# Runtime measurement registers (replayed from event log)
rtmr0_allow = [
  "111111111111111111111111111111111111111111111111111111111111111111111111111111111111111111111111",
]
```

Teep rejects empty measurement lists. Omit a field to inherit its global
value or, if absent, the built-in default. See
[measurement allowlists](docs/measurement_allowlists.md) for the checks
and how to update these values.

Standalone NEAR TLS-only chat probes add an operational `tls_inference` result.
An attempted failure blocks verification and cannot be listed in `allow_fail`.
This result is separate from the provider's E2EE factors and does not claim
E2EE success. See [standalone modes and captures](docs/providers/near/near_attestation.md#standalone-inference-and-captures).

## Re-verify a Capture

`teep verify PROVIDER --model MODEL --capture DIR` saves the requests and
responses of a verification. `teep verify --reverify DIR` verifies a saved
capture again with this teep:

1. Build teep with `make build`, so that the report names its version and
   commit.
2. Configure the provider of the capture. The API key can be a placeholder:
   a replay sends no request to the provider.
3. Run the command:

   ```sh
   NEARAI_API_KEY=placeholder ./teep verify --reverify DIR > reverified.txt
   ```

The output is a header and the new report. The header holds the version and
the commit of teep, the capture time and the verification time. A replay that
ends with an error prints the error text in place of the report. teep then
compares the report or the error text, without the header, with the
`report.txt` of the capture. It prints a difference to stderr and exits 1.

A new report has these limits:

- The allowlists, the policy and the TOML configuration are those of the
  teep that runs now, not of the capture.
- The verification time is the end of the capture. It applies to the Intel
  certificates, collateral and TCB status, to the NRAS and Proof of Cloud
  tokens, and to the ACI/1 keyset. A revocation after the capture is not
  seen. The AMD SEV-SNP and NVIDIA device certificates use the current time.
- The source of the Sigstore trusted root is in
  [Tinfoil provider support](docs/providers/tinfoil/tinfoil_support.md).
- The E2EE probe does not run. A capture of a blocked verification holds no
  probe result, so `e2ee_usable` stays skipped.
- Recording with `--capture` enforces a 10 MiB limit on each captured request
  and response body. If any recorded body exceeds 10 MiB, `--capture` fails
  closed instead of saving a truncated capture (so a run with `--capture` can
  fail where an uncaptured run succeeds).
