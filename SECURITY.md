# Security policy and boundaries

## Reporting a vulnerability

Report vulnerabilities privately to **security@neomantra.net**. Include the
ntpdf version or commit, operating system, affected loading/rendering path, and
a minimal reproduction or sample PDF. Do not put malicious documents or exploit
details in public issues.

## Choosing a loading path

PDF input, document text, metadata, filenames, and worker output are untrusted.
The security boundary depends on the renderer factory selected by the host:

| Path | Where PDF parsing and rendering happen | Boundary |
| --- | --- | --- |
| Default native widget | Pure-Go text extraction, preflight, and `ntpdf/native` rasterization in the host process | Memory-safe Go resource budgets, capability gates, and panic recovery, without an OS-confined child process |
| `WorkerRendererFactory` (`ntpdf` or `ntpdf/render`) | Pure-Go PDF preflight, text extraction, page metadata, and `ntpdf/native` rasterization inside an `ntmediabox` + `ntconfine` worker | OS process confinement (`Landlock`+`seccomp` / `sandbox-exec`) plus hostile-peer protocol, monotonic profile intersection, and metadata validation |
| Browser WASM / WASI | Pure-Go text extraction and `ntpdf/native` rasterization inside the Go WASM runtime | Browser or WASI linear-memory sandbox; no `ntmediabox` OS subprocess |
| Direct `pdfdoc.Open` / `render.Open` | In the calling process | Resource budgets, capability gates, and panic recovery; no process confinement |
| Custom factory or `WorkerConfig.Start` | Chosen by the application | Application responsibility |

The normal demos use the default rendering path. Selecting ImageMode alone does
not enable OS confinement. Applications handling hostile PDFs should explicitly
select `WorkerRendererFactory` and leave `AllowUnsandboxed` false.

For confined widget loads, the host reads or copies input bytes and sends
them to the worker. It consumes validated page boxes, positioned text runs, and
image counts from the worker, without calling the PDF parser on that input.
Worker startup, parsing, timeout, protocol, or metadata failures fail the load.
There is no automatic host PDF parsing or TextMode fallback after a confined
load failure. Local renderer failures may still fall back to local text mode.
A host that explicitly retries with a local factory is choosing a different
security boundary.

## Configuring the worker

Use the same limits for host file reads, worker requests, and worker serving:

```go
limits := ntpdf.Limits{MaxFileBytes: 32 << 20, MaxRenderPixels: 4 << 20}
pv := ntpdf.NewWithConfig(ntpdf.Config{
    Cols: 80, Rows: 24,
    Limits: limits,
    RendererFactory: ntpdf.WorkerRendererFactory(ntpdf.WorkerConfig{
        WorkerPath: "/absolute/path/to/pdf-worker",
        Limits: limits,
        Timeout: 10 * time.Second,
    }),
})
defer pv.Close()
```

The dedicated worker executable must enter worker serving before doing any
interactive application initialization:

```go
func main() {
    conn := ntmediabox.WorkerConn()
    defer conn.Close()
    limits := ntpdf.Limits{MaxFileBytes: 32 << 20, MaxRenderPixels: 4 << 20}
    if err := ntpdf.ServeWorker(conn, limits); err != nil {
        os.Exit(1)
    }
}
```

A combined application/worker binary can instead dispatch a dedicated flag to
this serving code before starting its TUI. Set `WorkerArgs` to that flag; an empty
`WorkerPath` uses the current executable. Do not launch the normal TUI as a
worker or write logs to the protocol stream.

On Linux, deploy a verified `ntconfine-stage` beside the host executable or supply
`StagePath` explicitly. A stage integrated into the worker binary requires an
early stage dispatch and explicit `StageArgs`; merely selecting the worker
executable is insufficient. Check `ntmediabox.Probe()` for platform support, but
also handle startup failures: a probe does not guarantee a particular policy can
be applied.

The default launcher verifies worker/stage executable ownership and permissions
through ntmediabox/ntconfine. It grants the worker the default library/font read
paths and execution of the verified worker and required dynamic loaders. It does
not grant document-directory access: document bytes travel over the protocol.
The application controls the source file path and must authorize that host-side
read itself.

On supported Linux systems, ntconfine applies Landlock and seccomp. On supported
macOS systems it uses `sandbox-exec`. Unsupported or unavailable confinement
fails closed by default. `AllowUnsandboxed: true` explicitly permits a child
process without OS confinement when enforcement is unavailable. `Start` replaces
the launcher entirely; it is a trusted integration hook and must provide its own
confinement, an interruptible connection, and cleanup that kills and reaps the
worker. See the upstream
[ntmediabox security policy](https://github.com/NimbleTerminal/ntmediabox/blob/main/SECURITY.md)
for its protocol and OS confinement boundaries.

## Limits, deadlines, and hostile worker output

- `Config.Limits.MaxFileBytes` bounds both in-memory input and the actual file
  read, including a file that grows after its size is checked. Zero uses the
  documented default; a negative value removes the application cap. These
  checks do not authorize paths or impose a timeout on host filesystem I/O.
  For in-memory loads, applications must bound buffers before supplying them:
  defensive ownership copies precede asynchronous load validation.
- `WorkerConfig.Limits` is sent with `pdf-open`. The worker combines positive
  requested limits with its own serving limits by taking the stricter value.
  A request cannot relax the worker's configured caps. The session retains the
  resulting parsing, DPI, and pixel limits. Use matching host and worker limits;
  host stream limits do not automatically configure a separately supplied factory.
- Worker open (including preflight and text extraction) and render RPCs have a
  default timeout of **15 seconds**. `WorkerConfig.Timeout` changes that bound;
  non-positive values use the default. `RenderPageContext` also honors a shorter
  caller deadline. Cancellation and transport/protocol errors close the
  connection and invoke cleanup. `Close` can interrupt an in-flight RPC without
  waiting for the rendering state lock. The timeout covers protocol operations,
  not a custom `Start` function or host file reads.
- ntmediabox validates frame lengths, dimensions, pixel budgets, and exact RGBA
  byte counts before allocating a host image. Its hard limits include **128 MiB
  input**, **8192 pixels per side**, and **32 Mi pixels per returned image**.
  Negative ntpdf limits cannot remove these bounds. The worker also checks
  session, request, and wire image budgets before allocating an RGBA conversion
  buffer; an application image-budget error can leave the session usable.
- PDF worker metadata uses a required versioned envelope (`internal/workerwire`)
  streamed incrementally per page and text run so neither worker nor host buffers
  unbounded intermediate run slices. Both sides enforce caps of **8 MiB**,
  **10,000 pages**, **100,000 total text runs**, and **1024 image placeholders
  per page**, with stricter configured page/image caps applied monotonically.
  Array counts and nesting/token budgets are checked before allocating typed
  page/run collections. Coordinates must be finite and within ±1 billion points;
  font names and individual text strings are bounded at 4096 bytes and 64 KiB
  respectively. Old workers without this envelope are rejected; deploy host and
  worker builds together.
- ntmediabox sanitizes worker error strings. Metadata bytes are structured
  untrusted data and are never printed directly. ntpdf filters non-printable
  characters when placing text and sanitizes its own status labels. Applications
  displaying filenames, extracted strings, or errors themselves must call
  `ntpdf.SanitizeForTerminal`.

## Limits of the guarantee

The local `pdfdoc` preflight checks stream/filter inflation budgets, cross-reference
and object-stream boundaries, page counts, and bounded tree/form traversal.
Downstream parser calls have panic recovery. These checks cannot preempt every
CPU loop or memory allocation in an in-process parser. A recovered panic also
does not establish that a document is safe.

Confinement restricts worker authority; it does not make the PDF decoder or its
reported text trustworthy. Wire limits bound returned objects, rather than all
worker heap usage or the aggregate memory of many workers. Apply external memory,
CPU, and concurrency controls where those guarantees are required. The OS/kernel,
ntconfine, ntmediabox, verified executable installation, host configuration, and
structured metadata decoder remain trusted components. Do not store secrets in
the library/font directories intentionally readable by the worker.

The widget's confined loading path does not confine separate application calls to
`pdfdoc.Open`, custom renderers, or example code that parses documents directly.
Wrappers around a worker factory must preserve its returned renderer capabilities
and errors; the package's own limits wrapper does so. Arbitrary custom wrappers
are trusted application code and can change the boundary.

## Review and validation

Preserve these invariants when changing worker integration:

- Confined loading never reparses PDF bytes in the host or falls back after a
  worker failure.
- Metadata is bounded and validated before it drives host allocation or layout;
  extracted strings cannot inject terminal controls.
- Requests have deadlines; cancellation, disposal, and invalid peer responses
  release the connection and worker exactly once.
- Worker limits cannot be relaxed by open/render requests, and image dimensions
  are checked before conversion or host allocation.
- Keep tests for malformed metadata, startup failure, stalled open/render RPCs,
  concurrent disposal, session caps, and sandboxed subprocess rendering.

Run native tests with the race detector, integration tests, vet, native and WASM
builds/tests, and the browser demo smoke checks. Sandboxed subprocess tests may
skip when the host cannot enforce confinement; such a skip is not validation of
that platform's sandbox.

### Fuzzing

`go test ./...` runs the seed corpus. To fuzz every target separately:

```sh
task fuzz                                  # 10 seconds per target, 2 workers
task fuzz FUZZTIME=60s FUZZPARALLEL=4        # duration and parallelism per target
```

| Package | Target | Invariant or boundary |
| --- | --- | --- |
| `.` | `FuzzDecodeWorkerPages` | Accepted metadata respects geometry, text, page/run counts, and configured image/page limits |
| `.` | `FuzzWorkerPagesRoundTrip` | Structured page metadata survives streaming encoding/decoding without loss and tighter page limits reject it |
| `.` | `FuzzSanitizeForTerminal` | Output is valid printable UTF-8 with C0/C1 and bidi controls stripped idempotently |
| `.` | `FuzzLayoutRuns` | Host viewport dimensions bound the grid; hostile text and coordinates cannot emit control characters or panic layout |
| `.` | `FuzzCheckedWorkerImage` | Image budgets agree with an arbitrary-precision bounds oracle; rejected images never reach pixel conversion |
| `./render` | `FuzzConfinedWorkerOpenMeta` | Confined `render` worker open metadata honors wire caps, geometry validation, and monotonic profile limits |
| `./pdfdoc` | `FuzzPDFStreamPreflight` | Arbitrary input exercises raw preflight without panic recovery hiding crashes |
| `./pdfdoc` | `FuzzPDFStructuredPreflight` | Rebuilt stream lengths, xref offsets, and compression let mutations reach object streams, xref records, and filter chains |
| `./pdfdoc` | `FuzzPDFXrefBoundaries` | Redirecting a live xref entry into an accepted document's string, comment, or stream is rejected |
| `./pdfdoc` | `FuzzPDFStreamFilterRoundTrip` | ASCIIHex, ASCII85, and literal/repeated RunLength streams decode back to their source bytes |
| `./pdfdoc` | `FuzzPDFStreamFilterChunks` | Malformed ASCIIHex and RunLength streams have bounded expansion and consistent output/errors across read sizes |
| `./native/cos` | `FuzzCOSOpen` | COS lexer, classic/stream xref tables, `/ObjStm` unpacking, and optional xref repair obey object/byte budgets without panicking |
| `./native/filter` | `FuzzLosslessFilters` | Flate, LZW, ASCIIHex, ASCII85, RunLength, CCITT Group 3/4 fax, and TIFF/PNG predictors enforce per-stream and cumulative inflation caps |
| `./native/filter` | `FuzzJBIG2Decode` | JBIG2 arithmetic/MMR/halftone/symbol segment decoding stays within pixel and allocation budgets on malformed bitstreams |
| `./native/filter` | `FuzzJPXDecode` | JPEG 2000 (`JPXDecode`) box/codestream/EBCOT/wavelet decoding stays within tile, component, and pixel budgets |
| `./native/inventory` | `FuzzInventoryInspect` | Upfront document feature inventory traverses cyclic/malformed catalogs and resources within object and depth budgets |
| `./native/font` | `FuzzType1Font` | Type 1 ASCII/`eexec`/CharString decryption and glyph outline parsing never panic or exceed contour bounds |
| `./native/font` | `FuzzEmbeddedFontPrograms` | TrueType, OpenType, CFF, and CIDFont program loaders handle truncated or hostile tables without panicking |
| `./native/text` | `FuzzCMapParser` | ToUnicode and CID CMap parsers bound code-space ranges, `bfrange` expansions, and `/UseCMap` recursion |
| `./native/color` | `FuzzType4Calculator` | PostScript Type 4 tint/shading calculator functions enforce stack, operator, and domain/range bounds without branching loops |
| `./native/color` | `FuzzICCProfile` | ICC v2/v4 profile header, tag table, LUT, and parametric curve parsers reject malformed offsets without out-of-bounds reads |
| `./native/content` | `FuzzContentInterpret` | Content-stream interpreter, nested Form XObjects, patterns, transparency groups, and text state honor operator/depth/pixel budgets |
| `./native/content` | `FuzzMeshShading` | Coons/Tensor/Gouraud mesh shadings (Types 4–7) bound bit-packed stream reads and subdivision depth |

`task fuzz` uses `scripts/fuzz.sh` to discover all 23 targets across the repository.
CI runs the same script for five seconds per target on pushes and pull
requests and uploads crash reproducers as the `fuzz-crash-corpus` artifact on
failure; the continuous campaigns are handled by
[ntfuzz](https://github.com/NimbleTerminal/ntfuzz). The existing `ntpdf` fleet entry
tracks `https://github.com/NimbleTerminal/ntpdf.git` on `main`, so new native Go
targets are discovered after they are pushed and the fleet syncs. No ntfuzz
runtime dependency or registration code is needed in this library.

Inspect project status and crashes at the
[public dashboard](https://fuzz.nimbleterminal.com) or its
[projects API](https://fuzz.nimbleterminal.com/api/projects). The public service
is a read-only snapshot; campaign configuration and crash triage belong to the
private ntfuzz operator service. Preserve minimized crash inputs in the affected
package's `testdata/fuzz/<target>/` directory before fixing the failure so both
normal tests and future campaigns retain the regression.

For one longer campaign, select an exact target:

```sh
go test ./pdfdoc -run='^$' -fuzz='^FuzzPDFStructuredPreflight$' -fuzztime=5m -parallel=4
```

All preflight and `ntpdf/native` fuzz targets cap input bytes, decoded stream
bytes, image pixels, recursion depth, and cooperative work time so pathological
inputs terminate cleanly rather than exhausting memory or CPU. Keep regression
inputs from real failures; Go writes minimized failing inputs under the affected
package's `testdata/fuzz/<target>/` directory.
