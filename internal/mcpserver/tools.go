package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file implements the five agent-facing MCP tools on top of Client
// (client.go, Plan 21-01). Each handler only maps tool input/output shapes
// and (for convert_file) owns progress notification -- the blocking/poll/
// redaction logic itself lives in Client. Handlers never inline file bytes
// (D-07): results always carry a presigned URL and/or a local path.
//
// Errors returned by these handlers are plain (non-jsonrpc) Go errors. The
// go-sdk's generic AddTool wrapper converts any such error into a
// CallToolResult{IsError: true} whose Content carries err.Error() verbatim,
// WITHOUT ever surfacing it as a protocol-level error (verified by reading
// mcp.toolForErr in the pinned v1.6.1 source) -- this is exactly the
// mechanism D-11 requires, so handlers simply return the underlying error.
//
// ERRC-03: consumers of this package branch on the typed *APIError.Code
// field (client.go), recovered via errors.As -- never by matching
// err.Error()'s text. classifyAPIError below is the one place that
// distinction is made; every handler that can surface a Client error routes
// it through classifyAPIError before returning. An unrecognized (or absent)
// code MUST fall through to the generic, unannotated error unchanged
// (docs/ERROR-CODES.md, Pitfall 12) -- a future additive code is safe here
// by construction, not by convention.

// classifyAPIError recovers a *APIError from err via errors.As and appends a
// structural, code-driven hint distinguishing retry-now (rate_limited) from
// do-not-retry (quota_exceeded) -- the exact ambiguity client.go:441-443
// documents as the reason the code was surfaced in the first place. The
// original error (and, for an *APIError, its unmodified Error() text) is
// always preserved via %w, so nothing here can hide or replace the
// server's own message. Any code not explicitly handled -- including "no
// code at all" and "not an *APIError at all" -- passes err through
// unchanged: the default/fallback branch every consumer of this contract
// must have (Pitfall 12).
func classifyAPIError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}

	switch apiErr.Code {
	case codeRateLimited:
		return fmt.Errorf("%w -- transient; safe to retry after the wait hint above", err)
	case codeQuotaExceeded:
		return fmt.Errorf("%w -- retrying immediately will not help; this client's quota will not reset until later", err)
	default:
		return err
	}
}

// ConvertFileInput is the input to the convert_file tool.
type ConvertFileInput struct {
	RevisionPath string         `json:"revision_path,omitempty" jsonschema:"For compare only. Use path and revision_path for two revisions of the same format. Set target_format to glb for STEP or png for PDF and DXF. Set opts.align for rigid STEP alignment or drawing translation. PDF accepts one-based opts.page and opts.revision_page. get_job_status returns the report and preview."`
	DataPath     string         `json:"data_path,omitempty" jsonschema:"For operation template, path to a JSON object file. Pass the DOCX template in path and set target_format to docx or pdf."`
	ImagePaths   []string       `json:"image_paths,omitempty" jsonschema:"Optional local PNG or JPEG files for operation template. Match each basename to its value in the JSON data."`
	Preview      map[string]any `json:"preview,omitempty" jsonschema:"optional conversion previews. Set enabled to true, sizes to up to three edges from 64 to 1280, format to webp or png, and animated to true only for video. Retrieve extra files with get_job_status."`
	Path         string         `json:"path" jsonschema:"absolute or relative path to an existing local regular file to convert"`
	Operation    string         `json:"operation,omitempty" jsonschema:"operation to perform on the file, defaults to convert when omitted. Set operation=optimize to reduce JPEG, PNG, WebP, PDF, MP4, MOV, MKV, WebM, MP3, M4A or OGG files. Use the same target_format as the source. Set operation=cutout for JPEG, PNG or WebP background removal to PNG or WebP. Set operation=diagram for Mermaid, PlantUML or Graphviz DOT to SVG or PNG with optional opts.background and PNG-only opts.scale. Set operation=tabular for CSV, XLSX, JSON and Parquet tables, using opts.sheet on XLSX input or opts.delimiter for CSV. Set operation=searchable with target_format pdf for scanned PDFs and images, using opts.language for OCR. Set operation=drawing to generate a PDF or SVG sheet from STEP, IGES or STL. Convert is a plain format conversion; sanitize rebuilds the file with the enumerated classes of construct removed and adds a report output (docs/SANITIZE.md); render creates a PNG preview for the pairs in operations.render. For operations.storyboard, select video frames as PNG, WebP or JSON using selection scene, interval or auto, columns, rows, width and timestamps. Omit opts for non-CAD previews. CAD files (step, iges, stl, dxf or dwg) can also produce optional measurements. With target_format zip, archive packs the file into a ZIP. The operations key of the list_supported_formats/GET /v1/formats response lists the pairs each operation serves; docs/CAD.md describes render and the cad class"`
	TargetFormat string         `json:"target_format,omitempty" jsonschema:"desired output format, e.g. jpg/png/webp -- provide exactly one of target_format or preset, never both, never neither"`
	Preset       string         `json:"preset,omitempty" jsonschema:"name of a saved conversion preset to apply -- provide exactly one of target_format or preset, never both, never neither"`
	Opts         map[string]any `json:"opts,omitempty" jsonschema:"Engine-specific options for target_format. Omit opts when using a preset. Media optimization defaults to lossless remuxing and can return the original file. Only with explicit mode=lossy may you set level to light, balanced (default) or strong. Video keeps its resolution and copies audio. Media does not accept quality or custom flags. For a drawing set operation=drawing and send STEP, IGES or STL with target_format pdf or svg. Choose opts.sheet a3 or a4, opts.projection first_angle or third_angle, opts.hidden_lines and optional STL opts.assume_unit. For operation repair send one STL, target_format stl, and optionally fill_holes true to cap triangular openings. CAD render options include view, size, quality, background, assume_unit, dimensions, render_mode, material, color, finish and layout. For STEP, IGES or STL renders to PNG, set render_mode to technical for simple shading or realistic for reflections and texture. Set progressive to true to request an optional draft before the final preview. Use finish brushed for directional grain or sandblasted for a fine matte texture in realistic mode. Set view to auto to select a camera by visible area and surface relief, or omit view for iso. Set color to source for embedded STEP surface colors. STEP and IGES accept body_surfaces entries with a zero-based body index from measurements.bodies and one or more overrides for material, color and finish. If render_mode is omitted, supplying any surface option selects realistic. Otherwise the default is technical. The dimensions boolean applies only to these 3D renders and defaults to true. Use false for an unannotated PNG. Use layout to name a paper layout of a DXF or DWG. See docs/CAD.md for values, defaults and applicable formats."`
	// Optional. Without it an agent could READ a correlation id on jobs
	// created elsewhere and never SET one on its own conversions (codex,
	// PR #23).
	CorrelationID string `json:"correlation_id,omitempty" jsonschema:"your own identifier for the operation that led to this conversion -- echoed back in the job status and in webhooks, and written to the service's logs beside the job id, so a job can be traced from your side. Optional; at most 128 printable ASCII characters without spaces. Not a trace id and carries no tracing semantics"`
}

// remoteExpiryNote is the expiry warning attached to remote-mode results
// (D-04): the presigned URL is the ONLY artifact the caller gets, so it must
// know the URL is short-lived and how to obtain a fresh one.
const remoteExpiryNote = "the presigned URL is short-lived; download it promptly, or call download_result with the job_id for a fresh URL"

// ConvertFileOutput is the result of a successful convert_file call. It
// never carries file bytes (D-07): only a presigned URL and (in local mode)
// a local path. In remote mode (D-04) local_path is omitted entirely and an
// expiry note accompanies the presigned URL.
type ConvertFileOutput struct {
	JobID        string `json:"job_id" jsonschema:"the id of the created conversion job"`
	PresignedURL string `json:"presigned_url" jsonschema:"short-lived presigned URL for downloading the converted file directly"`
	LocalPath    string `json:"local_path,omitempty" jsonschema:"local filesystem path (inside the server's OUTPUT_DIR) where the converted file was already downloaded; absent in remote (HTTP) mode"`
	TargetFormat string `json:"target_format" jsonschema:"the target_format that was requested; empty when a preset determined the output format instead"`
	ExpiryNote   string `json:"expiry_note,omitempty" jsonschema:"remote mode only: reminder that the presigned URL expires and how to get a fresh one"`
}

// convertFileHandler builds the convert_file tool handler bound to c. It
// blocks for the full conversion (D-04): upload, poll GetJob on every tick,
// download the result. On every poll tick, if (and only if) the calling
// request supplied a progress token, it emits a best-effort NotifyProgress
// so long-lived stdio clients see continuous forward progress instead of
// hitting an idle-window timeout (D-04, PITFALLS P1).
func convertFileHandler(c *Client) mcp.ToolHandlerFor[ConvertFileInput, ConvertFileOutput] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in ConvertFileInput) (*mcp.CallToolResult, ConvertFileOutput, error) {
		path, err := sanitizeInputPath(in.Path)
		if err != nil {
			return nil, ConvertFileOutput{}, err
		}

		files, err := in.templateFiles()
		if err != nil {
			return nil, ConvertFileOutput{}, err
		}
		var revision string
		if in.Operation == "compare" {
			if in.RevisionPath == "" {
				return nil, ConvertFileOutput{}, errors.New("compare requires revision_path")
			}
			revision, err = sanitizeInputPath(in.RevisionPath)
			if err != nil {
				return nil, ConvertFileOutput{}, err
			}
		} else if in.RevisionPath != "" {
			return nil, ConvertFileOutput{}, errors.New("revision_path requires compare")
		}
		var rawOpts string
		if len(in.Opts) > 0 {
			b, err := json.Marshal(in.Opts)
			if err != nil {
				return nil, ConvertFileOutput{}, fmt.Errorf("encode opts: %w", err)
			}
			rawOpts = string(b)
		}

		onTick := progressTicker(ctx, req)

		result, err := c.ConvertBlocking(ctx, CreateRequest{
			Preview:       in.Preview,
			TemplateFiles: files,
			RevisionPath:  revision,
			FilePath:      path,
			Operation:     in.Operation,
			Target:        in.TargetFormat,
			Preset:        in.Preset,
			Opts:          rawOpts,
			CorrelationID: in.CorrelationID,
		}, onTick)
		if err != nil {
			return nil, ConvertFileOutput{}, classifyAPIError(err)
		}

		out := ConvertFileOutput{
			JobID:        result.JobID,
			PresignedURL: result.DownloadURL,
			LocalPath:    result.LocalPath,
			TargetFormat: in.TargetFormat,
		}
		// Remote mode (D-04): LocalPath is already empty (ConvertBlocking
		// skipped the download); attach the expiry note so the agent knows
		// the URL is its only, short-lived handle on the result.
		if c.resultMode == ResultRemote {
			out.ExpiryNote = remoteExpiryNote
		}
		return nil, out, nil
	}
}

// progressTicker returns an onTick callback for Client.ConvertBlocking that
// emits a NotifyProgress notification per invocation, or nil when the
// calling request supplied no progress token (best-effort, silent no-op --
// D-04). Returning nil (rather than a callback that checks the token on
// every call) means req.Session is never dereferenced unless a token is
// actually present.
func progressTicker(ctx context.Context, req *mcp.CallToolRequest) func(status string) {
	token := req.Params.GetProgressToken()
	if token == nil {
		return nil
	}
	tick := 0
	return func(status string) {
		tick++
		// Best-effort: a failed progress notification must never fail the
		// conversion itself.
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
			ProgressToken: token,
			Message:       fmt.Sprintf("job status: %s", status),
			Progress:      float64(tick),
		})
	}
}

// sanitizeInputPath resolves raw to an absolute, cleaned path and confirms
// it names an existing regular file, before any network call is made
// (D-09: never touch the filesystem or upstream API with an unvalidated
// agent-supplied path).
func sanitizeInputPath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("path is required")
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve path %q: %w", raw, err)
	}
	abs = filepath.Clean(abs)
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("path %q: %w", raw, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("path %q is not a regular file", raw)
	}
	return abs, nil
}

// GetJobStatusInput is the input to the get_job_status tool.
type GetJobStatusInput struct {
	JobID string `json:"job_id" jsonschema:"the job id returned by convert_file, or a previous get_job_status/download_result call"`
}

// getJobStatusHandler builds the get_job_status tool handler bound to c
// (D-05): a non-blocking escape hatch for checking on a long-running job.
// JobStatus (client.go) already carries the exact shape we want to expose,
// so it doubles as this tool's typed Out.
func getJobStatusHandler(c *Client) mcp.ToolHandlerFor[GetJobStatusInput, JobStatus] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in GetJobStatusInput) (*mcp.CallToolResult, JobStatus, error) {
		js, err := c.GetJob(ctx, in.JobID)
		return nil, js, classifyAPIError(err)
	}
}

// DownloadResultInput is the input to the download_result tool.
type DownloadResultInput struct {
	JobID    string `json:"job_id" jsonschema:"the job id of a job whose status is done"`
	Filename string `json:"filename,omitempty" jsonschema:"optional local filename to save the result as (sanitized; always written inside OUTPUT_DIR, never at an agent-controlled path)"`
}

// DownloadResultOutput is the result of a successful download_result call.
// It never carries file bytes (D-07). In remote mode (D-04) local_path is
// omitted and the presigned URL (plus expiry note) is the entire result.
type DownloadResultOutput struct {
	LocalPath    string `json:"local_path,omitempty" jsonschema:"local filesystem path (inside OUTPUT_DIR) where the result was downloaded; absent in remote (HTTP) mode"`
	PresignedURL string `json:"presigned_url" jsonschema:"the presigned URL for the result"`
	ExpiryNote   string `json:"expiry_note,omitempty" jsonschema:"remote mode only: reminder that the presigned URL expires and how to get a fresh one"`
}

// downloadResultHandler builds the download_result tool handler bound to c
// (D-05): fetches the job, requires it to be done, and downloads the
// presigned result into OUTPUT_DIR. When the agent supplies a filename
// hint, it is sanitized via sanitizeBasename and used to rename the
// downloaded file -- still strictly inside OUTPUT_DIR (D-09); an
// unsanitizable hint is silently ignored in favor of the server-derived
// name Client.Download already chose.
func downloadResultHandler(c *Client) mcp.ToolHandlerFor[DownloadResultInput, DownloadResultOutput] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in DownloadResultInput) (*mcp.CallToolResult, DownloadResultOutput, error) {
		js, err := c.GetJob(ctx, in.JobID)
		if err != nil {
			return nil, DownloadResultOutput{}, classifyAPIError(err)
		}
		if js.Status != statusDone {
			return nil, DownloadResultOutput{}, fmt.Errorf("job %s is %s, not done -- use get_job_status to check on it", in.JobID, js.Status)
		}
		if js.DownloadURL == "" {
			return nil, DownloadResultOutput{}, fmt.Errorf("job %s is done but has no download URL", in.JobID)
		}

		// Remote mode (D-04): return the presigned URL itself -- never fetch
		// it, never write a file. The filename hint is meaningless without a
		// local file and is silently ignored.
		if c.resultMode == ResultRemote {
			return nil, DownloadResultOutput{PresignedURL: js.DownloadURL, ExpiryNote: remoteExpiryNote}, nil
		}

		localPath, err := c.Download(ctx, in.JobID, js.DownloadURL)
		if err != nil {
			return nil, DownloadResultOutput{}, classifyAPIError(err)
		}

		if in.Filename != "" {
			if renamed := sanitizeBasename(in.Filename); renamed != "" {
				target := filepath.Join(c.outputDir, renamed)
				if target != localPath {
					if err := os.Rename(localPath, target); err == nil {
						localPath = target
					}
				}
			}
		}

		return nil, DownloadResultOutput{LocalPath: localPath, PresignedURL: js.DownloadURL}, nil
	}
}

// ListSupportedFormatsInput is the (empty) input to the
// list_supported_formats tool.
type ListSupportedFormatsInput struct{}

// listSupportedFormatsHandler builds the list_supported_formats tool
// handler bound to c: a thin wrapper over GET /v1/formats (D-06).
// FormatsResponse (client.go) already carries the exact shape we want to
// expose, so it doubles as this tool's typed Out.
func listSupportedFormatsHandler(c *Client) mcp.ToolHandlerFor[ListSupportedFormatsInput, FormatsResponse] {
	return func(ctx context.Context, req *mcp.CallToolRequest, _ ListSupportedFormatsInput) (*mcp.CallToolResult, FormatsResponse, error) {
		fr, err := c.ListFormats(ctx)
		return nil, fr, classifyAPIError(err)
	}
}

// ListPresetsInput is the input to the list_presets tool.
type ListPresetsInput struct {
	IncludeInactive bool `json:"include_inactive,omitempty" jsonschema:"when true, also include inactive/superseded preset versions; default false returns only active presets"`
}

// ListPresetsOutput is the result of a successful list_presets call.
type ListPresetsOutput struct {
	Presets []Preset `json:"presets" jsonschema:"the resolved list of conversion presets (client-scoped overrides merged over system defaults)"`
}

// listPresetsHandler builds the list_presets tool handler bound to c: a
// thin wrapper over GET /v1/presets (D-06), which already returns the
// merged client+system view.
func listPresetsHandler(c *Client) mcp.ToolHandlerFor[ListPresetsInput, ListPresetsOutput] {
	return func(ctx context.Context, req *mcp.CallToolRequest, in ListPresetsInput) (*mcp.CallToolResult, ListPresetsOutput, error) {
		presets, err := c.ListPresets(ctx, in.IncludeInactive)
		if err != nil {
			return nil, ListPresetsOutput{}, classifyAPIError(err)
		}
		return nil, ListPresetsOutput{Presets: presets}, nil
	}
}
