# Changelog

## [0.3.0](https://github.com/linq-team/specter/compare/v0.2.0...v0.3.0) (2026-12-08)


### ⚠ BREAKING CHANGES

* **kiosk:** a kiosk (?kiosk=1) no longer rotates through the views every 60 seconds by default. Add &cycle=60 to its URL to keep rotating. While rotating, the previous build rewrote the URL to the view on screen, so a display reloads onto this build on whichever view it was showing: reopen it on the view you want.

### Features

* **kiosk:** stay on the chosen view unless ?cycle is set ([#22](https://github.com/linq-team/specter/issues/22)) ([373d82e](https://github.com/linq-team/specter/commit/373d82e6d38493ea14989772a7bfa7fad85d3160))

## [0.2.0](https://github.com/linq-team/specter/compare/v0.1.3...v0.2.0) (2026-12-08)


### Features

* accept several ingest tokens for rotation and per-source senders ([#20](https://github.com/linq-team/specter/issues/20)) ([b16e316](https://github.com/linq-team/specter/commit/b16e316bc0056ad408fd88d6c2cf9bdcedbe8651))
* **ingest:** accept 6xx status codes ([#16](https://github.com/linq-team/specter/issues/16)) ([dbb55be](https://github.com/linq-team/specter/commit/dbb55becd9be79f1414af53d595a602965f9102f))
* **ingest:** accept OpenTelemetry logs over OTLP/HTTP JSON ([#19](https://github.com/linq-team/specter/issues/19)) ([93281b4](https://github.com/linq-team/specter/commit/93281b4d81dea907398dd141a1a7a4f57717ad73))
* **metrics:** count ingest batches and records by format ([#21](https://github.com/linq-team/specter/issues/21)) ([155ea1c](https://github.com/linq-team/specter/commit/155ea1c691d9fb313a90e40fdf0acf584b5a7a20))


### Bug Fixes

* **scripts:** send a realistic traffic mix from send-sample ([#14](https://github.com/linq-team/specter/issues/14)) ([63cd125](https://github.com/linq-team/specter/commit/63cd1256a946957409db8a828907de7f4f8514d8))

## [0.1.3](https://github.com/linq-team/specter/compare/v0.1.2...v0.1.3) (2026-12-07)


### Bug Fixes

* **server:** draw arcs from other sources while Instant Logs runs ([#11](https://github.com/linq-team/specter/issues/11)) ([d0861be](https://github.com/linq-team/specter/commit/d0861be15549def227bcb9a0a7a400ce3aab43f2))
* **web:** keep endpoint paths whole in the inspect card ([#10](https://github.com/linq-team/specter/issues/10)) ([f539336](https://github.com/linq-team/specter/commit/f53933603da62e1b4e8c9234d3326ceb4e82916f))

## [0.1.2](https://github.com/linq-team/specter/compare/v0.1.1...v0.1.2) (2026-12-07)


### Bug Fixes

* **web:** version asset URLs so a CDN's browser cache cannot serve another build ([#7](https://github.com/linq-team/specter/issues/7)) ([bd5b25b](https://github.com/linq-team/specter/commit/bd5b25b241a4db506ec83721c44f57e3f96b730b))

## [0.1.1](https://github.com/linq-team/specter/compare/v0.1.0...v0.1.1) (2026-12-07)


### Bug Fixes

* pick up deploys and fresh scripts on open pages behind a CDN ([#6](https://github.com/linq-team/specter/issues/6)) ([aec4b74](https://github.com/linq-team/specter/commit/aec4b7463c1cd1e955ca9bd3a2fcdbb058809fdc))
* **summary:** bound the query window inside the store, not only in the handler ([#3](https://github.com/linq-team/specter/issues/3)) ([ff16de6](https://github.com/linq-team/specter/commit/ff16de61940f676a85a5ffdae8265d10584b9595))
* **summary:** size the per-minute slice by the window, not the request ([#5](https://github.com/linq-team/specter/issues/5)) ([d2b71e7](https://github.com/linq-team/specter/commit/d2b71e7e93cd8db2c6945265fb09d58563db04c5))

## 0.1.0 (2026-12-07)


### Features

* initial public release ([da23e2c](https://github.com/linq-team/specter/commit/da23e2c20609661f55b240f6a960f69b22d6af79))
