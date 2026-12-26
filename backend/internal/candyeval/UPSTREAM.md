# Native intelligence checks

The original tests, UI, interaction logic, renderers, scoring, retry policy and
history formats come from the existing customized Candy plugin
`0.4.4-ciallo.1` in `/home/ye/cpa-candy-custom`. That implementation provides
candy, Ciallo, fingerprint attribution and pelican drawing. Its MIT notice is
retained in LICENSE; detector and renderer notices remain beside their assets.

The Sub2API integration replaces the host boundary with native account
discovery and `OpenAIGatewayService.Forward`. It uses no loopback API key,
temporary model, plugin executor registration or copied OAuth credentials.
The original web application is embedded inside the Sub2API sidebar route;
only authentication, API transport and host theme integration are adapted.

Diagnostic requests contain only their actual prompt and optional media, with
empty instructions unless a test explicitly requires its own output format.
The native gateway skips default Codex prompt/tool injection for this internal
path; ordinary user requests retain their normal handling. Audio understanding
uses an embedded 16 kHz mono PCM WAV, generated with Windows Zira speech:
The secret word is lantern. The number is forty two.
The expected words are kept only in the server-side grader. HTTP or SSE errors,
empty replies and incorrect transcriptions never pass. Each audio attempt is
pinned to one account/model and is not retried. Audio and Ciallo share one
table/interaction implementation and keep separate persisted histories.
OAuth probes use input_audio.audio_url with a data URL; public API probes
retain the standard input_audio.data/format object. This is diagnostic-only.
