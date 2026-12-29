# Formats and operations

[Back to OctoConv](../README.md) · [Documentation](README.md)

Every job carries an **operation** as well as a format pair. `convert` is the default;
`sanitize` rebuilds a file in its own format with active content stripped; `render` draws a
CAD file as a PNG preview and adds its measurements as a second output with role
`measurements` ([`docs/MEASUREMENTS.md`](MEASUREMENTS.md)).

| Class | Converts | Engine |
|---|---|---|
| `image` | `png` `jpg` `webp` `heic` `tiff`, any-to-any | [libvips][libvips] |
| `image` | `png` → `pdf` when ImagePDF is approved and enabled | [ImagePDF](https://github.com/tileforge/octoconv-worker-imagepdf) |
| `document` | `docx` `xlsx` `pptx` `odt` `ods` `odp` → `pdf`; `docx`↔`odt`, `xlsx`↔`ods`, `pptx`↔`odp` | LibreOffice headless |
| `html` | `html` → `pdf` | headless Chromium |
| `audio` | `mp3` `wav` `m4a` `ogg` and video containers → `txt` `srt` `vtt` `json` | whisper.cpp |
| `av` | Optional `storyboard` for MP4, MOV, AVI, MKV and WebM → `png`, `webp` or `json` | [AV worker](API.md#video-storyboards) |
| `av` | `mov`/`avi`/`mkv`/`webm` → `mp4`; `mp4` → `webm`; audio extract; thumbnail | ffmpeg |
| `document` | `pdf` → `md`, `json` when DocParse is approved, enabled and ready | [DocParse](https://github.com/tileforge/octoconv-worker-docparse) |
| `ocr` | `jpg` `png` `tiff` `webp` `pdf` → `txt` `hocr` `alto` | Tesseract |
| `pandoc` | `md` `rst` `org` `latex` `html` `docx` `epub`, across a curated allowlist | pandoc |
| `probe` | `sanitize`: `pdf` `docx` `xlsx` `pptx` `jpg` `png` rebuilt in the same format, and `docm` `xlsm` `pptm` rebuilt into their macro-free extension; also serves `POST /v1/inspect` | in-process |
| `tectonic` | `latex` → `pdf`, single file or multi-file project | [tectonic][tectonic] |
| `cad` | `step`/`stp` and `iges`/`igs` → `stl`, binary, millimetres; `step` `iges` `stl` → `glb` with an approved v2 model converter; `dxf` → `svg` `pdf`; `dwg` → `svg` `pdf` `png`; `render`: `step` `iges` `stl` `dxf` `dwg` → `png` | OCCT through cadquery-ocp; VTK for 3D previews; ezdxf and librsvg for DXF and DWG |

`GET /v1/formats` returns this table as the service itself sees it — derived from the
converter registry, never hand-maintained.

[libvips]: https://www.libvips.org/
[tectonic]: https://tectonic-typesetting.github.io/

## PDF document structure

The optional `docparse` profile exposes two conversion pairs. Use one PDF
per job with `operation=convert` and either `target=md` (UTF-8 Markdown) or
`target=json` (native DoclingDocument JSON). The JSON contains page numbers,
text provenance, bounding boxes where available and table cells with row
and column spans. Check the document schema version before consuming it.

DocParse accepts empty conversion options and an optional still preview.
It shares the document attempt budget and input quota. Worker limits are
100 MiB, 64 pages, 3,600 points per side, 3,000,000 square points per page
and 32 MiB of primary output. Encrypted, oversized or incomplete documents
may fail at execution. Check tolerances, units and row associations against
the original. Treat exported markup as untrusted input.

The existing PDF text recognition routes remain with OCR. Pandoc retains
DOCX to Markdown. DocParse never registers a fallback in either engine.

## PDF tools

With the optional `document-pdf` profile, `operation=pdf` accepts PDF inputs
and produces a PDF (merge, extract or rotate) or a ZIP of individual pages
(split). See [PDF tools](API.md#pdf-tools) for ordered multipart examples.

## CAD comparison

The optional `cad-diff` role compares two STEP files and returns GLB, JSON
and PNG together. See [revision order and alignment](API.md#compare-step-revisions).

## Word templates

The optional `document-template` role fills DOCX using a JSON object file
and attached PNG or JPEG images. Choose `operation=template` and target
`docx` or `pdf`. See [template syntax and upload order](API.md#word-templates).
