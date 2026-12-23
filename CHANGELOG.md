# CHANGELOG

## v0.5.0 (2026-12-23)

### Features

- ✨ Add Anthropic as a provider in the example config ([`ced85e7`](https://github.com/alessiogilardi/gollm/commit/ced85e71613aa4cf90c8beca04301e9636fd744c))

## v0.4.0 (2026-12-22)

### Features

- ✨ Append the request ID to gateway error messages ([`182dca9`](https://github.com/alessiogilardi/gollm/commit/182dca93b76dcfbe584c970bcbaad7f6e8af82bc))
- ✨ Add /readyz based on keys and cooldowns ([`4be19f8`](https://github.com/alessiogilardi/gollm/commit/4be19f874bcf35966c5556893f3557a56a7866ec))
- ✨ Add static per-provider headers and never follow upstream redirects ([`54234c5`](https://github.com/alessiogilardi/gollm/commit/54234c5e4f69f61c60bb334721753d0985a47f12))
- ✨ Name clients by their keys and count requests per client ([`332090a`](https://github.com/alessiogilardi/gollm/commit/332090aa87667257fb83533453ba19930e56ae4f))
- ✨ Add server.passthrough and declared unsupported capabilities per target ([`09fbf7b`](https://github.com/alessiogilardi/gollm/commit/09fbf7b2c4716c989f51ca6f43e82e3b281e6826))
- ✨ Add when_all_cooling: refuse to answer at once when every target cools down ([`892c5c8`](https://github.com/alessiogilardi/gollm/commit/892c5c8a08621e9634aa060eb7b25dfafe59f7e1))
- ✨ Key cooldowns by provider and model and show the router's active cooldowns ([`6e15547`](https://github.com/alessiogilardi/gollm/commit/6e155477e8a5d568d2d552d2e4b97dedbaa558d1))

### Bug Fixes

- 🐛 Show client names that match prototype properties ([`bb37547`](https://github.com/alessiogilardi/gollm/commit/bb3754753675b19e2562736fb5259aed5108c35d))
- 🐛 Forbid Content-Encoding and Expect among provider headers ([`3975499`](https://github.com/alessiogilardi/gollm/commit/39754994351622173b21184ac13d5a16be883105))
- 🐛 Keep last_cooldown_until as the latest recorded cooldown ([`108c0c1`](https://github.com/alessiogilardi/gollm/commit/108c0c175df5298bad27d018cf01f270a2654fbd))
- 🐛 Forbid idempotency keys and X-Request-ID among provider headers ([`dd8542f`](https://github.com/alessiogilardi/gollm/commit/dd8542f86608435687a3d345998b16b399288476))
- 🐛 Judge a pinned alias by its first target in /readyz ([`8d2c235`](https://github.com/alessiogilardi/gollm/commit/8d2c235e5f52ccf7c4a954af2a79ff0a1bf2eb4d))
- 🐛 Forbid Accept-Encoding among provider headers ([`ac099fa`](https://github.com/alessiogilardi/gollm/commit/ac099faaa6d057c2f24a770410ffa2a47646418b))
- 🐛 Rotate over compatible targets only and match capability keys exactly ([`30bfa32`](https://github.com/alessiogilardi/gollm/commit/30bfa32995bb4ab21fa03832f0606d3351fe536a))
- 🩹 Suggest only aliases for an unknown model when passthrough is disabled ([`b704da1`](https://github.com/alessiogilardi/gollm/commit/b704da18867a8f07123a602c3a6f9bb10a91965d))

### Security

- 🔒️ Add server.protect_monitoring for /stats and /metrics with a dashboard login ([`43878ae`](https://github.com/alessiogilardi/gollm/commit/43878aeb173c629b2baf58f2a39d9739328fa2a8))

### Performance

- ⚡️ Detect capabilities without allocating and keep a round-robin turn per set of needs ([`6e10530`](https://github.com/alessiogilardi/gollm/commit/6e105300d8cd1cd7f61ec2f4bf1f39771363ddd4))

## v0.3.0 (2026-12-22)

### Features

- ✨ Allow per-provider timeouts that inherit the global ones ([`3ddc446`](https://github.com/alessiogilardi/gollm/commit/3ddc4464b490f8ba0a1988e9699e84839c6adaaf))
- ✨ Bound the time to receive a request body and the length of model names ([`bc12562`](https://github.com/alessiogilardi/gollm/commit/bc1256224d14fb498e83c67a9c59ff8e850065db))
- ✨ Add server.max_concurrent with an immediate 503 gateway_busy ([`2bd48be`](https://github.com/alessiogilardi/gollm/commit/2bd48bea1ff127324574bce2e8c682699e83ee17))

### Bug Fixes

- 🐛 Free the encoded request body while the response streams ([`b69b028`](https://github.com/alessiogilardi/gollm/commit/b69b0284b9263ee241087438dd61e773cece9fcd))
- 🐛 Recognise a body timeout hidden behind a chunked trailer error ([`2b0ac91`](https://github.com/alessiogilardi/gollm/commit/2b0ac9139a67e39fa807dcc78fb34132767b3997))
- 🐛 Lower the presized buffer and free a body that cannot be reused ([`cf3fd17`](https://github.com/alessiogilardi/gollm/commit/cf3fd176f46fdd5466b959eb2657f54783513d8c))
- 🐛 Cap the buffer sized from the declared body length ([`d78f5c5`](https://github.com/alessiogilardi/gollm/commit/d78f5c59e1be79f610224eb14d52cd0a905b9b0e))

### Performance

- ⚡️ Size the request buffer, reuse the encoded body and drop it before relaying ([`da4249d`](https://github.com/alessiogilardi/gollm/commit/da4249d36d57674ba734c139017008d4f8f0d515))

## v0.2.0 (2026-12-22)

### Features

- ✨ Show the service summary and expandable requests in the dashboard ([`fa924b0`](https://github.com/alessiogilardi/gollm/commit/fa924b01009bf9d451c5ad3e1bafcf04c01cf455))
- ✨ Add --access-log with one line per logical request ([`fea77fb`](https://github.com/alessiogilardi/gollm/commit/fea77fb8f936039b0ce0ab5246d2adda905fc9d4))
- ✨ Export client requests, failovers, inflight and usage coverage to Prometheus ([`cffba78`](https://github.com/alessiogilardi/gollm/commit/cffba787224d39f4a3890ea066815cbdb62741e6))
- ✨ Track every chat request from before authentication and return X-Request-ID ([`a764d94`](https://github.com/alessiogilardi/gollm/commit/a764d94eded73d3e8f69f0d45a8a5588e0980874))
- ✨ Attach attempts, outcome and upstream IDs to each logical request ([`bde0898`](https://github.com/alessiogilardi/gollm/commit/bde08985df5c235cd787b409ac935ee60a6621bd))
- ✨ Tell reported token counts apart from missing ones ([`3eeaf35`](https://github.com/alessiogilardi/gollm/commit/3eeaf3551ba49df9c1a1658f718c23eb6a121909))
- ✨ Model logical requests with outcomes, failovers and usage coverage ([`6d0fcee`](https://github.com/alessiogilardi/gollm/commit/6d0fcee56ac7dbdec85f29d995926f09ffe70f71))

### Bug Fixes

- 🐛 Copy the capped upstream ID so the long header is freed ([`673c0e4`](https://github.com/alessiogilardi/gollm/commit/673c0e4066d83f3ff1863ac80919e917213d16c6))
- 🐛 Cap the stored upstream request ID ([`6aaea51`](https://github.com/alessiogilardi/gollm/commit/6aaea51b16e7e61f5e70f351b1425ed343babf69))
- 🐛 Treat a failed flush as the client leaving ([`4746759`](https://github.com/alessiogilardi/gollm/commit/4746759938214fdb435ee346d88191627b1d790b))
- 🐛 Key the usage coverage by the response format ([`9b2a07e`](https://github.com/alessiogilardi/gollm/commit/9b2a07e138fd7dd01f3ff8d3d42a0fe4b59e74a8))
- 🐛 Answer 400 to a client that half-closes during the upload ([`ccc6ad1`](https://github.com/alessiogilardi/gollm/commit/ccc6ad14d5b6611b3d236a7a64807f8b3cbf3aae))
- 🐛 Record a handler panic as interrupted, not success ([`075232a`](https://github.com/alessiogilardi/gollm/commit/075232a82ee56a1fc65111466a9f90e6c2cd8839))
- 🐛 Note the first byte only once a write gets it through ([`2116710`](https://github.com/alessiogilardi/gollm/commit/21167109963500a1101703a3568fc6e7854f0a5b))
- 🐛 Keep a complete answer a success when the client closes after it ([`1bcf551`](https://github.com/alessiogilardi/gollm/commit/1bcf551dc837ee40ef5809f0e98f4ba10253274b))
- 🐛 Record a client leaving during the upload as canceled ([`6ce344f`](https://github.com/alessiogilardi/gollm/commit/6ce344fb39d97113f7a1442f3f50c799f652cbaa))
- 🐛 Class forwarded 4xx errors as http_4xx ([`c16b15f`](https://github.com/alessiogilardi/gollm/commit/c16b15f6a5cd44508f1abe1e3aa2e3dfb335f105))
- 🐛 Keep the 413 connection close behind the tracking writer and record the 401 reason ([`e1d2fb9`](https://github.com/alessiogilardi/gollm/commit/e1d2fb9c6be31a8866aa6d7306be417151706f75))
- 🐛 Keep the stream error cooldown when the client leaves ([`32034af`](https://github.com/alessiogilardi/gollm/commit/32034af0f7c23da173027051f115dcf10a18529c))

## v0.1.0 (2026-12-22)

### Breaking Changes

- 💥 Add the first_data timeout, on by default at 30s, and hold SSE comments until the first event ([`ac49b80`](https://github.com/alessiogilardi/gollm/commit/ac49b801ecbcfa796dbd3108f6716ed36a4b44ab))

### Features

- ✨ Add a load test that compares direct and gateway latency ([`8cb6035`](https://github.com/alessiogilardi/gollm/commit/8cb6035b615acb1a074f760f8be10f2d4e4d9003))
- ✨ Record errors sent inside a 200 stream as failed attempts ([`2fa20ea`](https://github.com/alessiogilardi/gollm/commit/2fa20eaea4513608c6689e5bc184fd3fc82e30d1))
- ✨ Add the idle timeout for upstream streams ([`58ee356`](https://github.com/alessiogilardi/gollm/commit/58ee356452920d8e5297083d1eeb7509b513f4e6))

### Bug Fixes

- 🐛 Make loadtest check that failover scenarios hit the failing provider ([`ff0941a`](https://github.com/alessiogilardi/gollm/commit/ff0941a8b8fbc0bdf72000c9ef9676cfcb7437f2))
- 🐛 Validate every event in the memtest and loadtest completeness checks ([`65f0a0a`](https://github.com/alessiogilardi/gollm/commit/65f0a0ab421a2f3f538a77af5b924bcad4345115))
- 🐛 Stop holding a stream once no data can start within the limit ([`3a1c6f6`](https://github.com/alessiogilardi/gollm/commit/3a1c6f66f89180d38a8977eaab483e73926577ec))
- 🐛 Apply the 64 KiB hold limit by position ([`9b4bb5c`](https://github.com/alessiogilardi/gollm/commit/9b4bb5cd756f3ad5b0df08f9cb56aa3af6780744))
- 🐛 Recognise SSE data after a BOM or a bare CR ([`c2b87c8`](https://github.com/alessiogilardi/gollm/commit/c2b87c88cece82df64f01dc0e0a2125b0fe49b41))
- 🐛 Match the SSE media type case-insensitively ([`096be02`](https://github.com/alessiogilardi/gollm/commit/096be02fbc9aa40d2b28741a953fc29f8beb3ba5))
- 🐛 Bound the time spent draining upstream error bodies ([`1ba8fd4`](https://github.com/alessiogilardi/gollm/commit/1ba8fd4fb82044741757476c9a2197fc920eb86f))
- 🐛 Treat a header timer that fired as a timeout even when the response arrived ([`9132f37`](https://github.com/alessiogilardi/gollm/commit/9132f37d9246415aaa0cb7be719182b46760b576))

### Performance

- ⚡️ Scan only new bytes of the SSE preamble ([`e4c4e7a`](https://github.com/alessiogilardi/gollm/commit/e4c4e7a78395633bd85bbabc70bd647f5fdbebcb))
