# MCP integration

[Back to OctoConv](../README.md) · [Documentation](README.md)

Both expose the same tools — `convert_file`, `get_job_status`, `download_result`,
`list_supported_formats`, `list_presets` — to any [Model Context Protocol][mcp] client. Each
is a zero-privilege HTTP client of the public API: it holds a client API key, never a
database, S3 or Redis credential.

For supported conversions, pass `preview` to `convert_file` as an object,
for example `{"enabled":true,"sizes":[128,512],"format":"webp"}`.
For an AV video source set `animated` to `true` inside that object to add a
short WebP clip. Read `get_job_status.outputs` for the separate links,
dimensions and animation flag. `download_result` keeps the primary file.

**`cmd/mcp-server`** speaks stdio, for a local agent:

```bash
go build -o octoconv-mcp ./cmd/mcp-server
```

```json
{
  "mcpServers": {
    "octoconv": {
      "command": "/path/to/octoconv-mcp",
      "env": {
        "OCTOCONV_BASE_URL": "http://localhost:8090",
        "OCTOCONV_API_KEY": "<raw-key-from-manage-clients>"
      }
    }
  }
}
```

Also reads `OCTOCONV_OUTPUT_DIR`, `OCTOCONV_CONVERT_TIMEOUT`, `OCTOCONV_POLL_INTERVAL`, and
`OCTOCONV_S3_DIAL_ADDR` for the operator-only case of redialing presigned downloads.

**`cmd/mcp-http`** speaks streamable HTTP, for in-cluster deployment
(`deploy/chart/octoconv/templates/deployment-mcp-http.yaml`, gated by `mcpHttp.enabled`):

- The transport is stateless: requests use `POST`, initialization does not issue
  `Mcp-Session-Id`, and `GET`/`DELETE` return `405`. Legacy incoming session IDs
  still pass through the key-ownership checks below.

- **Auth is per-request, not per-process.** The pod holds no API key. Every request carries
  `Authorization: ApiKey <key>`, rejected with `401` before any JSON-RPC code runs, and a
  session-key binding rejects (`403`) a request whose `Mcp-Session-Id` doesn't match the key
  that created it.
- **Results are presigned-only** — HTTP mode never writes to the pod's filesystem.
- **Config is `OCTOCONV_BASE_URL` + `MCP_HTTP_ADDR` only** (default `:8070`).
- **ClusterIP only**, behind a NetworkPolicy that default-denies ingress except `:8070` from
  within the release namespace. Reach it with
  `kubectl -n octoconv port-forward svc/mcp-http 8070:8070`.

[mcp]: https://modelcontextprotocol.io

## File optimization

Call `convert_file` with `operation=optimize` and a `target_format` matching
the input (`jpg`, `png`, `webp`, `pdf`, `mp4`, `mov`, `mkv`, `webm`, `mp3`,
`m4a` or `ogg`). Omit `opts` for lossless optimization. Audio and video
require the `av-optimize` profile. The default repackages the streams and
can yield zero savings.

Set `opts.mode=lossy` to re-encode video at the original resolution or
re-encode audio in an audio file. Video keeps its audio and subtitle tracks.
Only lossy media accepts `opts.level` (`light`, `balanced` by default, or
`strong`). Lossy mode also supports JPEG, WebP and PDF. Only JPEG and WebP
accept `opts.quality` in this mode. See the [optimization contract](API.md#file-optimization)
for limits, unsupported tracks and the original-file fallback.

## Background removal

Use `convert_file` with `operation=cutout` and `target_format=png` or `webp`
on a single JPEG, PNG or WebP. The `image-cutout` profile must be online.
See [background removal](API.md#background-removal) for input limits and
the optional `background` setting.

## Diagram rendering

Use `convert_file` with `operation=diagram`, `target_format=svg` or
`target_format=png` and one local Mermaid, PlantUML or DOT file in `path`.
Optionally set `opts.background` to `transparent`. For PNG, `opts.scale`
can be 1, 2 or 3. Use `get_job_status` to find the [output](API.md#diagram-rendering).

## Tables and searchable scans

Call `convert_file` with `operation=tabular`, `path` set to a CSV, XLSX, JSON
or Parquet file and `target_format` set to one of the other formats.
For XLSX, `opts.sheet` selects a worksheet. For CSV, `opts.delimiter` sets
the separator. See [table conversion](API.md#table-conversion).

To [produce a searchable PDF](API.md#searchable-pdf), set `operation=searchable`
and `target_format=pdf`. Use a PDF or supported scan in `path`. Set
`opts.language` to `eng`, `rus`, `eng+rus` or `rus+eng`.

## Create a drawing sheet

Use `convert_file` with `operation=drawing`, a single STEP, IGES or STL
in `path` and `target_format=pdf` or `svg`. Optional parameters are
`opts.sheet`, `opts.projection`, `opts.hidden_lines` and, for STL, `opts.assume_unit`.
Use `get_job_status` to find the sheet and its [JSON report](API.md#create-a-drawing-sheet).

## Repair an STL mesh

Call `convert_file` with `operation=repair`, `target_format=stl` and one STL
in `path`. The default leaves all openings intact. Only set `opts.fill_holes`
when isolated three-edge holes should be closed. Read the `report` output
before using the repaired mesh. See [STL repair](API.md#repair-an-stl-mesh).

## Compare drawings

Use `convert_file` with `operation=compare` and `target_format=png`.
Set `path` to the original and `revision_path` to the revised drawing.
Use two PDFs or two DXFs. Set `opts.page` and `opts.revision_page` to
select PDF sheets. Use `opts.align` to request translation.
See [Drawing Diff](API.md#compare-drawings).

## Compare STEP revisions

Call `convert_file` with `operation` set to `compare` and `target_format` set
to `glb`. Supply the original STEP in `path` and the revision in `revision_path`.
Each STEP can contain one part or a self-contained assembly. Both paths
must be accessible on the MCP host. Set `opts.align` to `true` only
when a rigid transform is desired. Use `get_job_status` to retrieve links to
the [report and preview](API.md#compare-step-revisions).

## Generate a document

Call `convert_file` with `operation` set to `template` and paths on the MCP
server host. Omit `image_paths` if the template needs no attached images.
The [template language](API.md#word-templates) is the same as the HTTP API.

```json
{
  "operation": "template",
  "path": "/work/quotation.docx",
  "data_path": "/work/order.json",
  "image_paths": ["/work/holder.png"],
  "target_format": "pdf"
}
```
