# Independent intelligence checks

The UI, interaction logic, renderers and history formats originated in the customized Candy plugin
`0.4.4-ciallo.1` in `/home/ye/cpa-candy-custom`. That implementation provides
candy, Ciallo, fingerprint attribution and pelican drawing. Its MIT notice is
retained in LICENSE; detector and renderer notices remain beside their assets.

Fingerprint detection follows Dubias itself. Its unchanged official Go SDK
owns challenge generation, Responses bodies, number parsing and scoring.
Each round sends three newly generated multilingual challenges once each.
Reference data and official conformance cases are pinned with the SDK to
8256f190c9cccb72e16ad0d2827e057644f657df. The detector has 89 model identities.
No coding-agent context or fixed enrollment environment is added by the test.

The independent service uses secret-free account discovery and a pinned-account
forwarding API backed by `OpenAIGatewayService.Forward`. No copied OAuth
credentials, temporary model or plugin executor registration is involved.
Sub2API's existing administrator-only custom menu embeds the application.
Its standard login token is verified by Sub2API, then exchanged for a local
HttpOnly session. All test code, assets and histories live in this module.

Diagnostic requests contain only their actual prompt and optional media, with
empty instructions unless a test explicitly requires its own output format.
The native gateway applies its normal account prompt and tool policies to
these requests, including default Codex instructions when needed. Audio understanding
uses an embedded 16 kHz mono PCM WAV, generated with Windows Zira speech:
The secret word is lantern. The number is forty two.
The expected words are kept only in the server-side grader. HTTP or SSE errors,
empty replies and incorrect transcriptions never pass. Each audio attempt is
pinned to one account/model and is not retried. Audio and Ciallo share one
table/interaction implementation and keep separate persisted histories.
OAuth probes use input_audio.audio_url with a data URL; public API probes
retain the standard input_audio.data/format object. This is diagnostic-only.
