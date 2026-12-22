# CHANGELOG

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
