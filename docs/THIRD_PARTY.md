# Third-Party Licenses & Notices

CNCdeck itself is licensed under the [MIT License](../LICENSE). All runtime dependencies are compatible with commercial and non-commercial use. Preserve the notices below when redistributing source or compiled binaries.

## Compiled Go dependencies

All Go modules compiled into the `cncdeck` binary use permissive MIT or BSD-3-Clause licenses (verified via `go list -deps ./...`):

| Module | Version | License | Copyright / Notice |
| --- | --- | --- | --- |
| `golang.org/x/sys` | `v0.49.0` | BSD-3-Clause | Copyright (c) 2009 The Go Authors |
| `modernc.org/sqlite` | `v1.61.0` | BSD-3-Clause (SQLite C source: Public Domain) | Copyright (c) 2017 The Sqlite Authors |
| `modernc.org/libc` | `v1.79.0` | BSD-3-Clause | Copyright (c) 2017 The Libc Authors |
| `modernc.org/mathutil` | `v1.7.1` | BSD-3-Clause | Copyright (c) 2014 The mathutil Authors |
| `modernc.org/memory` | `v1.12.1` | BSD-3-Clause | Copyright (c) 2017 The Memory Authors |
| `github.com/google/uuid` | `v1.6.0` | BSD-3-Clause | Copyright (c) 2009, 2014 Google Inc. |
| `github.com/remyoudompheng/bigfft` | `v0.0.0-20230129092748-24d4a6f8daec` | BSD-3-Clause | Copyright (c) 2012 The Go Authors |
| `github.com/dustin/go-humanize` | `v1.1.0` | MIT | Copyright (c) 2005–2008 Dustin Sallings |
| `github.com/mattn/go-isatty` | `v0.0.24` | MIT | Copyright (c) Yasuhiro MATSUMOTO |
| `github.com/ncruces/go-strftime` | `v1.1.0` | MIT | Copyright (c) 2022 Nuno Cruces |

Full license texts for Go modules are distributed with each module in the Go module cache (`go env GOMODCACHE`).

## Embedded browser dependencies

These libraries are embedded locally in `api/web/vendor/`. There are no CDN requests at runtime and no Node.js dependency to run the daemon.

| Library | Version | License | Source |
| --- | --- | --- | --- |
| Three.js | `0.186.1` | MIT | [Source commit](https://github.com/mrdoob/three.js/tree/9b4a2ac29c63ccb43fd51c5661f2f873ac2c39b8) |
| occt-import-js | `0.0.23` | LGPL-2.1 | [Source commit, OpenCascade submodule, and build instructions](https://github.com/kovacsv/occt-import-js/tree/c2148e54b456b571238d35cac037d304053d64b2) |
| OpenCASCADE Technology (OCCT) | (submodule of `occt-import-js` `0.0.23`) | LGPL-2.1 | Linked via `occt-import-js` above |

### Three.js (MIT)

Three.js uses the MIT license. Its core/module builds, `OrbitControls`, `STLLoader`, and license (`api/web/vendor/THREE-LICENSE.txt`) are in `api/web/vendor/`. The addon imports were changed from the bare `three` package name to `./three.module.js`; no other library code was changed.

### occt-import-js and OpenCASCADE (LGPL-2.1)

`occt-import-js` and its OpenCASCADE dependency are licensed under the GNU Lesser General Public License v2.1 (LGPL-2.1). Full license texts are supplied in `api/web/vendor/license.occt-import-js.txt` and `api/web/vendor/license.occt.txt`.

- The JavaScript and WebAssembly files (`occt-import-js.js`, `occt-import-js.wasm`) are unmodified npm distribution files.
- `occt-import-js` runs isolated inside a disposable Web Worker (`api/web/model-worker.js`) for client-side STEP/IGES/BREP conversion and is dynamically loaded over HTTP from the embedded asset bundle.
- **Compliance when distributing binaries:** Preserve `api/web/vendor/license.occt-import-js.txt`, `api/web/vendor/license.occt.txt`, and this notice, and provide access to the corresponding source linked above. Anyone wishing to use a modified or rebuilt version of `occt-import-js` can replace the files in `api/web/vendor/` and rebuild with a standard `go build`.
- The main UI does not permit JavaScript string evaluation. The separate `model-worker.js` response permits it because Emscripten's embind generates call wrappers. CAD conversion happens in this disposable worker, which receives model bytes without API credentials and is terminated after conversion or timeout.

To reproduce the browser dependencies, install the exact versions into a temporary npm directory with lifecycle scripts disabled. Copy the two Three.js builds, the two addons (changing their import paths), its license, and `occt-import-js`'s JS/WASM and license files from `dist`. Run browser tests after updating versions.

## Protocol provenance and vendor CAD

- **Carvera protocol:** CNCdeck independently implements the Carvera legacy text and framed TCP protocols from observed wire behavior and protocol specifications documented in [PROTOCOL.md](PROTOCOL.md). It contains no GPL firmware source, CNC-Proxy code, or QuickLZ code.
- **Vendor fixture CAD:** Vendor STEP models (such as Saunders Machine Works fixture plates and vises) are **not** bundled in this repository. Only nominal hole coordinates and dimensional metadata are stored in `workspace/smw_*.json`; optional visual STEP models are downloaded and cached locally on user request.
