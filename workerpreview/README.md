# Optional conversion previews

This Go module is shared by the conversion workers. Core supplies a
validated plan in `assignment.extensions.preview`. An absent plan leaves
the regular output path unchanged.

Render the source once inside its existing job directory. Resize the
result to one to three square PNG or lossless WebP files. Input files are
checked by their original renderer. The separate intermediate PNG is
limited to 24 MiB and 4,194,304 pixels before decoding. Both wide and
tall posters can fit this limit. The largest
requested image has role `preview`. Smaller files use `thumbnail`.
An optional video clip adds a separate 320 px animated WebP.

Generate before cleaning up the job directory. Upload optional files
only after staging the primary result. Send the resulting receipts in
`complete.extensions.previews`. Missing or failed variants are omitted.

Run `go test ./...` and `go vet ./...` from this directory.
