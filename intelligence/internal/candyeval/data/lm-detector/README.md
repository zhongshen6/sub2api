# Dubias fingerprint detector

Source: https://github.com/Ikaleio/dubias (MIT)

Pinned commit: 8256f190c9cccb72e16ad0d2827e057644f657df

The official, unchanged Go SDK is in third_party/dubias. Sampling uses its
GenerateChallenges and BuildRequest APIs; offline scoring uses Analyze in
relaxed mode. Each round generates three multilingual challenges asking for
distinct counts between 292 and 332. No enrollment-scene system or user prefixes
are attached. Each challenge is sent once through the Sub2API account gateway.

shared_detector.bin is copied byte-for-byte from that commit. models.json keeps
the matching bank build time, revision, ordered identities and response counts.
The bank has 89 model identities and 4285 references, built 2026-12-22.
The SDK validates the bank-to-detector binding when loading the embedded data.

Run node update-dubias.mjs REPO COMMIT from the intelligence directory to export
SDK code, data, license and official conformance fixtures together. The SDK
source is not modified for Sub2API transport. The old scorer is not included.

Every detection record retains its detector SHA-256 and model-match verdict.
Probabilities compare only included identities and are not proof of identity.
Sub2API still applies its normal account prompt, proxy and model-mapping rules.
