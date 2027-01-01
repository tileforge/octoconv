#!/usr/bin/env bash
# Use a disposable runner and the exact native image built by this PR.
set -euo pipefail
umask 077
family=${1#worker-}
conversion=$family
profile=$family
render="$family-render"
case "$1" in
    worker-image-cutout) source_file=internal/e2e/testdata/text_sample.png; target=png; render="" ;;
    worker-image) source_file=internal/e2e/testdata/text_sample.png; target=jpg ;;
    worker-imagepdf) source_file=internal/e2e/testdata/text_sample.png; target=pdf; render="" ;;
    worker-docparse) source_file=internal/convert/testdata/ocr/born_digital.pdf; target=md; render="" ;;
    worker-document) source_file=internal/e2e/testdata/sample.docx; target=pdf ;;
    worker-html) source_file=internal/e2e/testdata/sample.html; target=pdf ;;
    worker-diagram) source_file=""; target=svg; render="" ;;
    worker-tabular) source_file=""; target=json; render="" ;;
    worker-ocr) source_file=internal/convert/testdata/ocr/born_digital.pdf; target=txt ;;
    worker-pandoc) source_file=internal/e2e/testdata/sample.md; target=html ;;
    worker-tectonic) source_file=internal/convert/testdata/tectonic/corpus/single-s.tex; target=pdf ;;
    worker-av) source_file=""; target=webm ;;
    worker-cad) source_file=internal/convert/testdata/cad/public/2020_corner_bracket-Corner.step
        conversion=cad-convert; render=""; target=stl ;;
    worker-caddraw) source_file=internal/convert/testdata/cad/public/hatches_1.dxf
        conversion=caddraw-convert; profile=cad; render=""; target=svg ;;
    *) echo "Unexpected renderer" >&2; exit 2 ;;
esac
[[ "$2" == amd64 || "$2" == arm64 ]]
tag="octoconv-build/$1:$2"
roles=("$conversion")
if [[ "$family" == image || "$family" == document || "$family" == av ]]; then
    roles+=("$family-optimize")
    profile="$profile,$family-optimize"
fi
if [[ "$family" == av ]]; then
    roles+=(av-storyboard)
    profile="$profile,av-storyboard"
fi
if [[ "$family" == ocr ]]; then
    roles+=(ocr-searchable)
    profile="$profile,ocr-searchable"
fi
if [[ "$family" == document ]]; then
    roles+=(document-pdf document-template)
    profile="$profile,document-pdf,document-template"
fi
if [[ -n "$render" ]]; then roles+=("$render"); profile="$profile,$render"; fi
tmp=$(mktemp -d)
export COMPOSE_PROFILES=$profile API_PORT=28671 FILES_PORT=28672 STANDALONE_SUBNET_PREFIX=10.231.251
project="octoconv-preview-$(openssl rand -hex 8)"
dc() { docker compose --env-file /dev/null -p "$project" -f deploy/standalone/compose.yaml -f "$tmp/check.yaml" "$@"; }
cleanup() {
    local rc=$?
    if (( rc != 0 )); then dc logs --tail 30 "${roles[@]}" || true; fi
    dc down --volumes --timeout 15 || rc=1
    rm -rf "$tmp"
    exit "$rc"
}
echo "services:" > "$tmp/check.yaml"
for role in "${roles[@]}"; do
    cat >> "$tmp/check.yaml" <<EOF
  $role:
    build: !reset null
    image: $tag
    pull_policy: never
EOF
done
trap cleanup EXIT
if [[ "$1" == worker-av ]]; then
    source_file="$tmp/sample.mp4"
    docker run --rm --network none --read-only --cap-drop=ALL --entrypoint ffmpeg "$tag" \
      -loglevel error -f lavfi -i testsrc2=size=320x240:rate=5 -t 2 -c:v mpeg4 \
      -movflags frag_keyframe+empty_moov -f mp4 pipe:1 > "$source_file"
fi
# The extra role must use its own pinned image, outside the image-worker override.
if [[ "$family" == image ]]; then roles+=(archive); fi
dc up -d --wait --build "${roles[@]}"
dc exec -T core cat /identity/ca.crt > "$tmp/ca.crt"
dc exec -T core /bin/sh /launcher clients create preview-check > "$tmp/client"
awk '/^api key / {print "Authorization: ApiKey "$NF}' "$tmp/client" > "$tmp/header"
test -s "$tmp/header"
api() { curl --fail --silent --show-error --noproxy '*' --max-time 20 -H "@$tmp/header" "$@"; }
base="http://127.0.0.1:$API_PORT/v1"
wait_job() {
    local job=$1 expected=${2:-done}
    for _ in {1..90}; do
        api "$base/jobs/$job" > "$tmp/result"
        case "$(jq -er .status "$tmp/result")" in
            "$expected") return ;;
            done|failed|canceled) jq '{status,error_code}' "$tmp/result"; exit 1 ;;
        esac
        sleep 2
    done
    return 1
}
download_result() {
    local url=$1 destination=$2
    [[ "$url" == "https://files.localhost:$FILES_PORT/"* ]]
    curl --noproxy '*' --max-time 30 --fail --silent --show-error --cacert "$tmp/ca.crt" \
      --resolve "files.localhost:$FILES_PORT:127.0.0.1" "$url" -o "$destination"
}

# Wait for optional roles to open their protocol sessions before admission.
wait_pair() {
    for _ in {1..60}; do
        if api "$base/formats" | jq -e --arg op "$1" --arg engine "$2" --arg source "$3" --arg target "$4" \
            'any(.operations[$op][$engine].pairs[]?; . == [$source,$target])' >/dev/null; then
            return 0
        fi
        sleep 1
    done
    return 1
}

if [[ "$family" == image || "$family" == document || "$family" == av ]]; then
    sample=internal/e2e/testdata/text_sample.png
    fmt=png
    if [[ "$family" == document ]]; then
        sample=internal/convert/testdata/ocr/born_digital.pdf
        fmt=pdf
    elif [[ "$family" == av ]]; then
        sample=$source_file
        fmt=mp4
    fi
    wait_pair optimize "$family" "$fmt" "$fmt"
    check_optimization() {
        local optjob
        optjob=$(api -F operation=optimize "$@" -F "target=$fmt" -F "file=@$sample" "$base/jobs" | jq -er .job_id)
        wait_job "$optjob"
        api "$base/jobs/$optjob?include=operation" >"$tmp/opt-result"
        download_result "$(jq -er .download_url "$tmp/opt-result")" "$tmp/optimized"
        jq -e --argjson src "$(wc -c <"$sample")" --argjson dst "$(wc -c <"$tmp/optimized")" '
            .operation=="optimize" and $dst>0 and $dst<=$src and
            .optimization == {input_bytes:$src,output_bytes:$dst,saved_bytes:($src-$dst),unchanged:($src==$dst)}
        ' "$tmp/opt-result" >/dev/null
        if jq -e '.optimization.unchanged' "$tmp/opt-result" >/dev/null; then
            cmp "$tmp/optimized" "$sample"
        fi
    }
    check_optimization
    if [[ "$family" == av ]]; then
        check_optimization -F 'opts={"mode":"lossy","level":"balanced"}'
    fi
    echo "Verified $family optimization"
fi

if [[ "$family" == image ]]; then
    # A JPEG decoder can successfully read just the first picture. Check
    # the same file on its own so a missing codec cannot satisfy the guard.
    sample=internal/convert/testdata/sanitize/exif_gps.jpg
    fmt=jpg
    wait_pair optimize image jpg jpg
    check_optimization
    cat "$sample" "$sample" > "$tmp/joined.jpg"
    for mode in lossless lossy; do
        rejected=$(api -F operation=optimize -F target=jpg -F "opts={\"mode\":\"$mode\"}" \
            -F "file=@$tmp/joined.jpg" "$base/jobs" | jq -er .job_id)
        wait_job "$rejected" failed
        jq -e '.error_code == "engine_error" and .error_message == "expected a valid single-frame image"
               and .download_url == null and (.outputs | length) == 0' "$tmp/result" >/dev/null
    done
    echo "Verified single-frame JPEG and refusal of concatenated pictures in both modes"

    # Cross both archive modes with a real worker conversion. The public
    # catalog advertises only files -> zip, even while unpacking internally.
    wait_pair archive archive files zip
    wait_pair convert image png jpg
    files=(internal/e2e/testdata/sample.png internal/e2e/testdata/text_sample.png)
    packed=$(api -F operation=archive -F target=zip \
        -F "file=@${files[0]}" -F path=sample.png \
        -F "file=@${files[1]}" -F path=nested/text_sample.png "$base/jobs" | jq -er .job_id)
    wait_job "$packed"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/input.zip"
    converted=$(api -F operation=convert -F source=png -F target=jpg \
        -F "file=@$tmp/input.zip" "$base/jobs" | jq -er .job_id)
    wait_job "$converted"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.zip"
    python3 - "$tmp" "${files[@]}" <<'PYZIP'
from pathlib import Path
from sys import argv
from zipfile import ZipFile

root = Path(argv[1])
names = ["sample.png", "nested/text_sample.png"]
with ZipFile(root / "input.zip") as original, ZipFile(root / "output.zip") as result:
    if sorted(original.namelist()) != sorted(names):
        raise SystemExit("Archive pack changed member paths")
    if sorted(result.namelist()) != sorted(name[:-4] + ".jpg" for name in names):
        raise SystemExit("Converted ZIP has unexpected member paths")
    for name, path in zip(names, argv[2:]):
        if original.read(name) != Path(path).read_bytes():
            raise SystemExit("Archive pack changed input bytes")
        data = result.read(name[:-4] + ".jpg")
        if not data.startswith(b"\xff\xd8\xff") or not data.endswith(b"\xff\xd9"):
            raise SystemExit("Missing JPEG data after ZIP extraction")
print("Verified ZIP pack, extraction, per-member conversion and repack")
PYZIP
fi

if [[ "$family" == image-cutout ]]; then
    wait_pair cutout image png png
    for dest in png webp; do
        job=$(api -F operation=cutout -F "target=$dest" -F "file=@$source_file" -F 'opts={"background":"#168a85"}' "$base/jobs" | jq -er .job_id)
        wait_job "$job"
        download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.$dest"
        if [[ "$dest" == png ]]; then
            test "$(od -An -tx1 -N8 "$tmp/output.png" | tr -d ' \n')" = 89504e470d0a1a0a
        else
            test "$(dd if="$tmp/output.webp" bs=1 skip=8 count=4 2>/dev/null)" = WEBP
        fi
    done
    echo "Verified cutout PNG and WebP"
    exit 0
fi

if [[ "$family" == diagram ]]; then
    wait_pair diagram document mmd svg
    printf 'flowchart LR\n A[Start] --> B[Finish]\n' > "$tmp/chart.mmd"
    printf '@startuml\nAlice -> Bob : Hello\n@enduml\n' > "$tmp/chart.puml"
    printf 'digraph G { a -> b }\n' > "$tmp/chart.dot"
    for fmt in mmd puml dot; do
        for dest in svg png; do
            job=$(api -F operation=diagram -F "target=$dest" -F "file=@$tmp/chart.$fmt" "$base/jobs" | jq -er .job_id)
            wait_job "$job"
            download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.$dest"
            if [[ "$dest" == svg ]]; then
                grep -Fq '<svg' "$tmp/output.svg"
            else
                test "$(od -An -tx1 -N8 "$tmp/output.png" | tr -d ' \n')" = 89504e470d0a1a0a
            fi
        done
    done
    echo "Verified all diagram pairs"
    exit 0
fi

if [[ "$family" == tabular ]]; then
    wait_pair tabular document csv parquet
    printf 'sku,amount\n00123,12\n' > "$tmp/data.csv"
    job=$(api -F operation=tabular -F target=parquet -F "file=@$tmp/data.csv" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/data.parquet"
    job=$(api -F operation=tabular -F target=json -F "file=@$tmp/data.parquet" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/data.json"
    jq -e '. == [{"sku":"00123","amount":12}]' "$tmp/data.json"
    echo "Verified CSV to Parquet to JSON with zero-padded identifiers"
    exit 0
fi

if [[ "$family" == ocr ]]; then
    wait_pair searchable ocr pdf pdf
    job=$(api -F operation=searchable -F target=pdf -F 'file=@internal/convert/testdata/ocr/multipage_image_only.pdf' "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/searchable.pdf"
    docker run -i --rm --network none --read-only --entrypoint pdftotext "$tag" - - < "$tmp/searchable.pdf" > "$tmp/text.txt"
    grep -Eq 'Page 3 scan' "$tmp/text.txt"
    echo "Verified searchable scan"
fi

cat > "$tmp/check.go" <<'GO'
package main
import ("fmt"; "image/png"; "os")
func main() {
    img, err := png.Decode(os.Stdin)
    if err != nil { panic(err) }
    b := img.Bounds()
    if b.Dx()!=1280 || b.Dy()!=1280 { panic(b) }
    for y:=0; y<b.Dy(); y++ {
        for x:=0; x<b.Dx(); x++ {
            if img.At(x,y)!=img.At(0,0) {
                fmt.Println("Verified non-uniform 1280x1280 PNG")
                return
            }
        }
    }
    panic("blank preview")
}
GO
GOTOOLCHAIN=local GO111MODULE=off go build -o "$tmp/check" "$tmp/check.go"
check_png() { "$tmp/check" < "$tmp/output.png"; }

if [[ -n "$render" ]]; then
    api "$base/formats" | jq -e --arg engine "$family" '.operations.render[$engine].pairs | length > 0'
    job=$(api -F operation=render -F target=png -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    jq -e '.operation=="render" and .status=="done"' "$tmp/result"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.png"
    check_png
fi

if [[ "$family" == docparse ]]; then
    for _ in {1..45}; do
        if api "$base/formats" | jq -e 'any(.engines.document.pairs[]?; . == ["pdf","md"])' >/dev/null; then
            break
        fi
        sleep 1
    done
fi

motion=false
if [[ "$family" == av ]]; then motion=true; fi
settings=$(jq -cn --argjson motion "$motion" '{enabled:true,format:"png",sizes:[128,1280],animated:$motion}')
job=$(api -F "preview=$settings" -F "target=$target" -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
wait_job "$job"
jq -e --arg target "$target" --argjson motion "$motion" '
    . as $job |
    any(.outputs[]; .role=="primary" and .url==$job.download_url and .format==$target) and
    any(.outputs[]; .role=="thumbnail" and .width==128 and .height==128 and .format=="png") and
    (any(.outputs[]; .animated==true and .format=="webp" and .width==320)==$motion)
' "$tmp/result"
download_result "$(jq -er '.outputs[] | select(.role=="preview" and .animated==false and .width==1280) | .url' "$tmp/result")" "$tmp/output.png"
check_png
echo "Verified automatic previews for $family"

if [[ "$family" == docparse ]]; then
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.md"
    grep -Fq 'extractable text' "$tmp/output.md"
    job=$(api -F target=json -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.json"
    jq -e '(.pages | length) == 1 and any(.texts[]; .prov[0].page_no == 1 and (.text | contains("extractable text")))' "$tmp/output.json"
fi

if [[ "$family" == pandoc ]]; then
    job=$(api -F target=docx -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/output.docx"
    python3 - "$tmp/output.docx" <<'PYDOC'
import sys
from xml.etree import ElementTree
from zipfile import ZipFile

with ZipFile(sys.argv[1]) as doc:
    ElementTree.fromstring(doc.read("[Content_Types].xml"))
    body = ElementTree.fromstring(doc.read("word/document.xml"))
    if "OctoConv Pandoc Sample" not in "".join(body.itertext()):
        raise SystemExit("DOCX is missing the Markdown heading")
print("Verified sandboxed Markdown to DOCX through Standalone")
PYDOC
fi

if [[ "$family" == av ]]; then
    api "$base/formats" | jq -e 'any(.operations.storyboard.av.pairs[]?; . == ["mp4","webp"])'
    job=$(api -F operation=storyboard -F target=json -F 'opts={"selection":"interval","rows":2,"columns":2}' \
        -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    jq -e 'has("operation") | not' "$tmp/result"
    api "$base/jobs/$job?include=operation" | jq -e '.operation=="storyboard"'
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/frames.json"
    jq -e '(.frames | length)==4 and .columns==2 and .rows==2 and (.frames[0].time_ms < .frames[3].time_ms)' "$tmp/frames.json"
    job=$(api -F operation=storyboard -F target=webp -F 'opts={"selection":"scene"}' \
        -F "file=@$source_file" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/sheet.webp"
    docker run --rm -i --network none --read-only --cap-drop=ALL --entrypoint ffmpeg "$tag" \
      -v error -xerror -i pipe:0 -f null - < "$tmp/sheet.webp"
fi

if [[ "$family" == document ]]; then
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/original.pdf"
    api "$base/formats" | jq -e 'any(.operations.pdf.document.pairs[]?; . == ["pdf","zip"])'
    cover=internal/convert/testdata/ocr/born_digital.pdf
    page_text() {
        docker run --rm -i --network none --read-only --cap-drop=ALL --entrypoint pdftotext "$tag" \
            -f 1 -l 1 - - < "$1"
    }
    page_text "$cover" > "$tmp/cover.txt"
    page_text "$tmp/original.pdf" > "$tmp/original.txt"
    if cmp -s "$tmp/cover.txt" "$tmp/original.txt"; then
        echo "PDF order check needs distinct first pages" >&2
        exit 1
    fi
    job=$(api -F operation=pdf -F target=pdf -F 'opts={"action":"merge"}' \
        -F "file=@$cover;filename=part.pdf" -F "file=@$tmp/original.pdf;filename=part.pdf" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/combined.pdf"
    job=$(api -F operation=pdf -F target=zip -F 'opts={"action":"split","pages":"1-2"}' \
        -F "file=@$tmp/combined.pdf" "$base/jobs" | jq -er .job_id)
    wait_job "$job"
    download_result "$(jq -er .download_url "$tmp/result")" "$tmp/pages.zip"
    python3 - "$tmp/pages.zip" <<'PY'
import sys
from pathlib import Path
from zipfile import ZipFile

with ZipFile(sys.argv[1]) as doc:
    if doc.namelist() != ["page-0001.pdf", "page-0002.pdf"]:
        raise SystemExit("Unexpected split pages")
    for name in doc.namelist():
        page = doc.read(name)
        if not page.startswith(b"%PDF-"):
            raise SystemExit("Expected a PDF page")
        Path(sys.argv[1]).with_name(name).write_bytes(page)
PY
    page_text "$tmp/page-0001.pdf" > "$tmp/first.txt"
    page_text "$tmp/page-0002.pdf" > "$tmp/second.txt"
    cmp "$tmp/cover.txt" "$tmp/first.txt"
    cmp "$tmp/original.txt" "$tmp/second.txt"
    echo "Verified ordered PDF merge and split through Standalone"
fi

if [[ "$family" == document ]]; then
    python3 - "$tmp" <<'PYTEMPLATE'
import sys
from pathlib import Path
from zipfile import ZipFile
root = Path(sys.argv[1])
(root / "data.json").write_text('{"customer":"Workshop","code":"OC-321"}')
with ZipFile("internal/e2e/testdata/sample.docx") as src, ZipFile(root / "form.docx","w") as out:
    for part in src.namelist():
        data = src.read(part)
        if part == "word/document.xml":
            data = b'''<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">
<w:body><w:p><w:r><w:t>{{ cust</w:t></w:r><w:r><w:t>omer }} / {{ code }}</w:t></w:r></w:p>
<w:p><w:r><w:t>{{ qr code }}</w:t></w:r></w:p></w:body></w:document>'''
        out.writestr(part,data)
PYTEMPLATE
    for kind in docx pdf; do
        job=$(api -F operation=template -F "target=$kind" -F "file=@$tmp/form.docx" \
            -F "file=@$tmp/data.json" "$base/jobs" | jq -er .job_id)
        wait_job "$job"
        download_result "$(jq -er .download_url "$tmp/result")" "$tmp/filled.$kind"
    done
    python3 - "$tmp/filled.docx" <<'PYVERIFY'
from xml.etree import ElementTree
from zipfile import ZipFile
import sys
with ZipFile(sys.argv[1]) as z:
    text = ''.join(ElementTree.fromstring(z.read("word/document.xml")).itertext())
    if "Workshop / OC-321" not in text or "{{" in text or not z.read("word/media/octoconv-1.png").startswith(b"\x89PNG"):
        raise SystemExit("Invalid filled document")
PYVERIFY
    page_text "$tmp/filled.pdf" > "$tmp/filled.txt"
    grep -q 'Workshop / OC-321' "$tmp/filled.txt"
    echo "Verified DOCX and PDF templates"
fi
