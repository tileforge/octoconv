"""Build the exact Core and worker sources selected by Standalone."""

import argparse
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parent.parent
COMPOSE = ROOT / "deploy/standalone/compose.yaml"
MANIFESTS = ROOT / "cmd/standalone/manifests"
REPO = "tileforge/octoconv"
ARCHES = ("amd64", "arm64")
CORE = {
    "core": "deploy/standalone/Dockerfile",
    "api": "Dockerfile.api",
    "webhook-worker": "Dockerfile.webhook-worker",
    "mcp-http": "Dockerfile.mcp-http",
}
RENDERERS = {"image", "document", "av", "html", "ocr", "pandoc", "tectonic"}
TOOLS = {
    "core": ["octoconv", "standalone", "api", "manage-clients", "curl"],
    "worker-cad": ["cad-worker", "cad-guard", "cad-mesh", "cad-fingerprint", "cad-diff", "cad-render", "cad-stl"],
    "worker-caddraw": ["cad-worker", "cad-guard", "cad-dxf", "cad-dwg", "rsvg-convert", "pdfinfo", "pdftoppm"],
    "worker-imagepdf": ["python"],
    "worker-antivirus": ["antivirus-worker", "clamd", "freshclam"],
    "worker-docparse": ["python", "tesseract"],
    "worker-diagram": ["python", "dot", "java", "rsvg-convert", "tini"],
    "worker-tabular": ["python"],
    "worker-archive": ["archive-worker"],
    "worker-audio": ["audio-worker", "whisper-cli", "ffmpeg"],
    "worker-av": ["av-worker", "ffmpeg", "ffprobe"],
    "worker-document": ["document-worker", "soffice", "pdfinfo", "pdftoppm", "qpdf"],
    "worker-html": ["html-worker", "chromium-headless-shell", "pdftoppm"],
    "worker-image": ["image-worker", "vips", "jpegtran", "optipng", "cwebp"],
    "worker-image-cutout": ["image-worker", "vips", "python3"],
    "worker-ocr": ["ocr-worker", "tesseract", "pdftoppm", "python3"],
    "worker-pandoc": ["pandoc-worker", "pandoc", "weasyprint", "pdftoppm"],
    "worker-probe": ["probe-worker", "tini", "gs", "pdfinfo"],
    "worker-tectonic": ["tectonic-worker", "tectonic", "pdfinfo", "pdftoppm"],
}
TAG = re.compile(r"v(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)(?:\.(?:0|[1-9]\d*))?", re.ASCII)


def output(*args):
    return subprocess.check_output(args, text=True).strip()


def run(*args, **kwargs):
    subprocess.run(args, check=True, **kwargs)


def recipes(services):
    """Deduplicate shared builds, rejecting unpinned sources and unknown roles."""
    catalog = {name: {"context": str(ROOT), "dockerfile": path}
               for name, path in CORE.items()}
    for service in ("bootstrap", "configure", "renew", "core"):
        build = services[service]["build"]
        if (set(build) != {"context", "dockerfile"} or Path(build["context"]).resolve() != ROOT
                or build["dockerfile"] != CORE["core"]):
            raise ValueError(f"{service}: Standalone Core build changed")
    for role in ("cad-drawing", "cad-fingerprint", "cad-repair", "caddraw-diff", "cad-diff", "cad-convert", "cad-render", "caddraw-convert", "caddraw-render"):
        if not services.get(role, {}).get("build"):
            raise ValueError(f"{role}: missing CAD build")
    for role in ("antivirus", "antivirus-daemon", "antivirus-updates"):
        if not services.get(role, {}).get("build"):
            raise ValueError(f"missing {role} build")
    if not services.get("document-template", {}).get("build"):
        raise ValueError("missing document template build")
    if not services.get("document-pdf", {}).get("build"):
        raise ValueError("missing PDF tools build")
    if not services.get("ocr-searchable", {}).get("build"):
        raise ValueError("missing searchable PDF build")
    if not services.get("av-storyboard", {}).get("build"):
        raise ValueError("missing AV storyboard build")
    for role in ("image-optimize", "document-optimize", "av-optimize"):
        if not services.get(role, {}).get("build"):
            raise ValueError(f"missing {role} build")
    for family in RENDERERS:
        if not services.get(family, {}).get("build") or not services.get(family + "-render", {}).get("build"):
            raise ValueError(f"{family}: missing conversion or preview build")
    for role, service in services.items():
        if role in ("bootstrap", "configure", "renew", "core") or "build" not in service:
            continue
        name = "worker-" + (role.split("-")[0] if role.startswith(("cad-", "caddraw-")) else role)
        family = "cad" if name in ("worker-cad", "worker-caddraw") else role
        if role.endswith("-render") and role.removesuffix("-render") in RENDERERS:
            family = role.removesuffix("-render")
            name = "worker-" + family
        if role in ("antivirus-daemon", "antivirus-updates"):
            family, name = "antivirus", "worker-antivirus"
        if role == "image-optimize":
            family, name = "image", "worker-image"
        if role in ("document-pdf","document-template","document-optimize"):
            family, name = "document", "worker-document"
        if role == "image-cutout":
            family = "image"
        if role == "ocr-searchable":
            family, name = "ocr", "worker-ocr"
        if role in ("av-storyboard", "av-optimize"):
            family, name = "av", "worker-av"
        build = service["build"]
        expected = f"https://github.com/tileforge/octoconv-worker-{family}.git#"
        if (name not in TOOLS or not re.fullmatch(re.escape(expected) + "[0-9a-f]{40}", build["context"])):
            raise ValueError(f"{role}: expected a pinned OctoConv worker")
        if name in ("worker-html", "worker-tectonic"):
            if not build.get("dockerfile_inline"):
                raise ValueError(f"{role}: missing inline Dockerfile")
        elif build.get("dockerfile") != {"worker-caddraw": "Dockerfile.drawing", "worker-image-cutout": "Dockerfile.cutout"}.get(name, "Dockerfile"):
            raise ValueError(f"{role}: unexpected Dockerfile")
        if (set(build) - {"context", "dockerfile", "dockerfile_inline"}
                or (build.get("dockerfile_inline") and build.get("dockerfile"))):
            raise ValueError(f"{role}: unsupported build options")
        if catalog.setdefault(name, build) != build:
            raise ValueError(f"{role}: roles no longer share a build")
    if set(catalog) != set(CORE) | set(TOOLS):
        raise ValueError("incomplete image catalog")
    return catalog


def catalog():
    # Keep expressions literal. A release must never consume the developer's .env.
    config = output("docker", "compose", "--env-file", "/dev/null", "--profile", "*",
                    "-f", str(COMPOSE), "config", "--no-interpolate", "--format", "json")
    return recipes(json.loads(config)["services"])


def check_manifests(name, context):
    stem = name.removeprefix("worker-")
    expected = [p for p in MANIFESTS.glob("manifest-*.json")
                if (p.stem.split("-")[1] == stem and p.stem != "manifest-image-cutout")
                or (stem == "image-cutout" and p.stem == "manifest-image-cutout")]
    if not expected:
        raise ValueError(f"{name}: no approved manifest")
    for path in expected:
        if path.read_bytes() != (context / "schema" / path.name).read_bytes():
            raise ValueError(f"{name}: approved manifest differs from {path.name}")


def checkout(recipe, name, temp):
    url, revision = recipe["context"].split("#")
    context = temp / "worker"
    run("git", "init", "--quiet", "--separate-git-dir", str(temp / "repo"), str(context))
    run("git", "-C", str(context), "fetch", "--no-tags", "--depth=1", url, revision)
    run("git", "-C", str(context), "checkout", "--quiet", "--detach", revision)
    if output("git", "-C", str(context), "rev-parse", "HEAD") != revision:
        raise ValueError("worker revision mismatch")
    (context / ".git").unlink()
    check_manifests(name, context)
    return context, revision


def local_name(name, arch):
    return f"octoconv-build/{name}:{arch}"


def build(name, arch, version, revision):
    recipe = catalog()[name]
    tag = local_name(name, arch)
    with tempfile.TemporaryDirectory() as work:
        context, source = (ROOT, revision) if name in CORE else checkout(recipe, name, Path(work))
        if "dockerfile_inline" in recipe:
            dockerfile = Path(work) / "Dockerfile"
            dockerfile.write_text(recipe["dockerfile_inline"].replace("$$", "$"))
        else:
            dockerfile = context / recipe["dockerfile"]
        run("docker", "buildx", "build", "--load", "--provenance=false", "--pull",
            "--platform", f"linux/{arch}", "-t", tag, "-f", str(dockerfile),
            "--label", f"org.opencontainers.image.source=https://github.com/{REPO}",
            "--label", f"org.opencontainers.image.revision={revision}",
            "--label", f"org.opencontainers.image.version={version}",
            "--label", f"io.octoconv.source-revision={source}", str(context))
        # The test target shares the worker's runtime. Only the worker tag
        # is eligible for inspection and export as a release artifact.
        if name == "worker-pandoc":
            tests = f"{tag}-integration"
            run("docker", "buildx", "build", "--load", "--provenance=false",
                "--platform", f"linux/{arch}", "--target", "integration",
                "-t", tests, "-f", str(dockerfile), str(context))
            run("docker", "run", "--rm", "--network", "none", "--read-only",
                "--tmpfs", "/tmp", "--tmpfs", "/var/tmp", "--cap-drop=ALL",
                "--security-opt=no-new-privileges", tests)
    inspect_image(tag, arch, version, revision)
    # No keys, mounts, network or worker registration during the smoke test.
    smoke = ["docker", "run", "--rm", "--network", "none", "--read-only",
             "--cap-drop=ALL", "--security-opt=no-new-privileges", "--entrypoint", "/bin/sh", tag, "-ec"]
    run(*smoke, 'test "$(id -u)" != 0; for tool do command -v "$tool"; done',
        "check", *TOOLS.get(name, [name]))
    if name == "core":
        run(*smoke, "octoconv worker --help")
    if name == "worker-image-cutout":
        run(*smoke, "python3 -I -B /opt/cutout/segment.py --check")
    if name == "worker-diagram":
        run(*smoke, "test -r /opt/diagram/plantuml.jar && python -c 'import octoconv_worker_diagram, mmdr, defusedxml'")
    if name == "worker-tabular":
        run(*smoke, "python -c 'import octoconv_worker_tabular, pyarrow.parquet, openpyxl, defusedxml'")
    if name == "worker-ocr":
        run(*smoke, "python3 -I -B -c 'import pikepdf'")
    if name == "worker-docparse":
        run(*smoke, "python fetch_models.py && python -c 'import octoconv_worker_docparse, docling'")
    if name == "worker-imagepdf":
        run(*smoke, "python -c 'import octoconv_worker_imagepdf, img2pdf, pypdf, jsonschema'")


def inspect_image(tag, arch, version, revision):
    image = json.loads(output("docker", "image", "inspect", tag))[0]
    labels = image["Config"]["Labels"]
    if (image["Os"] != "linux" or image["Architecture"] != arch
            or labels["org.opencontainers.image.revision"] != revision
            or labels["org.opencontainers.image.version"] != version):
        raise ValueError(f"{tag}: image platform or provenance mismatch")
    return image["Id"]


def release_version():
    if os.environ["GITHUB_EVENT_NAME"] != "release":
        return "check"
    tag = os.environ["GITHUB_REF_NAME"]
    if (not TAG.fullmatch(tag) or len(tag) > 128
            or os.environ["GITHUB_REF"] != "refs/tags/" + tag
            or os.environ["GITHUB_REPOSITORY"] != REPO):
        raise ValueError("not a supported Core release tag")
    return tag


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("command", choices=["plan", "build"])
    parser.add_argument("image", nargs="?")
    parser.add_argument("arch", nargs="?", choices=ARCHES)
    args = parser.parse_args()
    version = release_version()
    revision = os.environ["GITHUB_SHA"]
    if output("git", "rev-parse", "HEAD") != revision:
        raise ValueError("checkout does not match the workflow revision")
    if args.command == "plan":
        if version != "check":
            run("git", "merge-base", "--is-ancestor", revision, "refs/remotes/origin/main")
            if output("git", "rev-parse", f"refs/tags/{version}^{{commit}}") != revision:
                raise ValueError("release tag moved")
        print(json.dumps(sorted(catalog())))
    else:
        if not args.image or not args.arch:
            parser.error("build requires an image and architecture")
        build(args.image, args.arch, version, revision)


if __name__ == "__main__":
    main()
