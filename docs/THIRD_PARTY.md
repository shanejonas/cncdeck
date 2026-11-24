# Browser dependencies

These libraries are embedded locally. There are no CDN requests at runtime and no
Node.js dependency to run the daemon. Vendor fixture CAD is not part of these files.

| Library | Version | Source |
|---|---|---|
| Three.js | 0.186.1 | [Source commit](https://github.com/mrdoob/three.js/tree/9b4a2ac29c63ccb43fd51c5661f2f873ac2c39b8) |
| occt-import-js | 0.0.23 | [Source commit, OpenCascade submodule, and build instructions](https://github.com/kovacsv/occt-import-js/tree/c2148e54b456b571238d35cac037d304053d64b2) |

Three.js uses the MIT license. Its core/module builds, OrbitControls, STLLoader,
and license are in `api/web/vendor`. The addon imports were changed from the bare
`three` package name to `./three.module.js`; no other library code was changed.

occt-import-js and its OpenCascade dependency have LGPL licenses and applicable
exceptions/notices supplied in `license.occt-import-js.txt` and `license.occt.txt`
in the same directory. The JS and WASM are unmodified npm distribution files.
The corresponding source and build instructions are linked above; preserve the
licenses and notices when distributing the application. Modified/rebuilt library
files can replace these files and be incorporated with a normal Go rebuild.

The main UI does not permit JavaScript string evaluation. The separate
`model-worker.js` response permits it because Emscripten's embind generates call
wrappers. CAD conversion happens in this disposable worker, which receives model
bytes without API credentials and is terminated after conversion or timeout.

To reproduce the dependencies, install the exact versions into a temporary npm
directory with lifecycle scripts disabled. Copy the two Three.js builds, the two
addons (changing their import paths), its license, and occt-import-js's JS/WASM
and license files from `dist`. Run browser tests after updating versions.
