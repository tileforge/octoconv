#!/usr/bin/env python3
"""Promote a published UI index matching the Standalone source pin. No registry writes."""
import argparse
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[1]
DEPLOY = ROOT / "deploy" / "standalone"
IMAGE = "ghcr.io/tileforge/octoconv-ui"
REFERENCE = re.compile(re.escape(IMAGE) + r":v[0-9]+\.[0-9]+\.[0-9]+@sha256:[a-f0-9]{64}")
INSTALL = runpy.run_path(str(ROOT / "octoconv"))


def output(*args):
    return subprocess.check_output(args, cwd=DEPLOY, text=True).strip()


def expected():
    model = json.loads(output("docker", "compose", "--env-file", "/dev/null", "-f", "compose.yaml",
                              "-f", "ui-source.yaml", "--profile", "ui", "config", "--format", "json"))
    services = model["services"]
    revision = INSTALL["source_revision"](services)
    pair = INSTALL["ui_pair"](services)
    if not revision or not pair:
        raise ValueError("Expected a versioned UI source pin.")
    return {"org.opencontainers.image.version": pair["version"],
            "org.opencontainers.image.source": "https://github.com/tileforge/octoconv-ui",
            "org.opencontainers.image.revision": revision,
            "io.octoconv.core.revision": pair["core"]}


def verify(reference, labels):
    tag = IMAGE + ":" + labels["org.opencontainers.image.version"]
    if not REFERENCE.fullmatch(reference) or reference.split("@")[0] != tag:
        raise ValueError("Expected the pinned version and a complete sha256 index digest.")
    inspect = ["docker", "buildx", "imagetools", "inspect"]
    digest = re.search(r"^Digest:\s+(sha256:[0-9a-f]{64})\s*$", output(*inspect, tag), re.MULTILINE)
    if not digest or reference != tag + "@" + digest[1]:
        raise ValueError("The published tag does not match this digest.")
    immutable = IMAGE + "@" + digest[1]
    index = json.loads(output(*inspect, "--raw", immutable))
    seen = set()
    for entry in index["manifests"]:
        platform = entry["platform"]
        arch = platform["architecture"]
        if platform["os"] != "linux" or arch not in ("amd64", "arm64") or arch in seen:
            raise ValueError("Unexpected or duplicate platform in the published image.")
        if not re.fullmatch(r"sha256:[0-9a-f]{64}", entry["digest"]):
            raise ValueError("Invalid architecture digest.")
        child = IMAGE + "@" + entry["digest"]
        config = json.loads(output(*inspect, "--format", "{{json .Image}}", child))
        if (config["os"] != "linux" or config["architecture"] != arch
                or any((config["config"].get("Labels") or {}).get(k) != v for k, v in labels.items())):
            raise ValueError("Published UI provenance mismatch for " + arch)
        seen.add(arch)
    if seen != {"amd64", "arm64"}:
        raise ValueError("Both Linux architectures are required.")


def promote(reference):
    path = DEPLOY / "compose.yaml"
    overlay = DEPLOY / "ui-source.yaml"
    pin = overlay.read_bytes()
    text = path.read_text()
    matches = list(REFERENCE.finditer(text))
    if len(matches) != 1 or "${OCTOCONV_UI_IMAGE:-" + matches[0][0] + "}" not in text:
        raise ValueError("Expected exactly one registry UI default.")
    verify(reference, expected())
    # A partial write must never truncate the working Compose definition.
    with tempfile.NamedTemporaryFile(mode="w", dir=DEPLOY, delete=False) as pending:
        replacement = Path(pending.name)
        try:
            pending.write(text.replace(matches[0][0], reference))
            pending.flush()
            os.fsync(pending.fileno())
            pending.close()
            replacement.chmod(path.stat().st_mode & 0o777)
            if overlay.read_bytes() != pin or path.read_text() != text:
                raise ValueError("UI or Compose pin changed during verification.")
            os.replace(replacement, path)
        finally:
            replacement.unlink(missing_ok=True)
    print("Verified both platform images. Review the local change to deploy/standalone/compose.yaml.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("image", help="full version and digest printed by the UI release workflow")
    try:
        promote(parser.parse_args().image)
    except (ValueError, KeyError, TypeError, OSError, subprocess.CalledProcessError, INSTALL["InstallError"]) as exc:
        sys.exit("UI promotion failed: " + str(exc))
