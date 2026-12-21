"""Promote two tested native Docker archives into one versioned GHCR image."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys

from release_images import ARCHES, CORE, REPO, TOOLS, inspect_image, local_name, output, release_version, run

DIGEST = re.compile(r"sha256:[0-9a-f]{64}")


def manifest(ref, *, allow_missing=False):
    result = subprocess.run(["docker", "manifest", "inspect", ref], text=True, capture_output=True)
    if result.returncode == 0:
        return json.loads(result.stdout)
    # A connection or authentication failure gives no evidence that a tag is free.
    if allow_missing and re.search(r"no such manifest:|manifest unknown", result.stderr, re.IGNORECASE):
        return None
    raise RuntimeError(f"cannot inspect {ref}: {result.stderr}")


def verify_index(index, repo, ids):
    descriptors = index.get("manifests", [])
    platforms = {(d["platform"]["os"], d["platform"]["architecture"]): d["digest"]
                 for d in descriptors}
    if len(descriptors) != len(ARCHES) or set(platforms) != {("linux", a) for a in ARCHES}:
        raise ValueError(f"{repo}: expected exactly linux/amd64 and linux/arm64")
    for arch in ARCHES:
        digest = platforms["linux", arch]
        if not DIGEST.fullmatch(digest) or manifest(f"{repo}@{digest}")["config"]["digest"] != ids[arch]:
            raise ValueError(f"{repo}: {arch} differs from tested image")


def promote(repo, version, refs, ids):
    target = f"{repo}:{version}"
    existing = manifest(target, allow_missing=True)
    if existing is None:
        run("docker", "manifest", "create", target, *refs)
        verify_index(manifest(target), repo, ids)
        run("docker", "manifest", "push", "--purge", target)
        existing = manifest(target)
    # Re-running only failed jobs can safely encounter a matching release.
    verify_index(existing, repo, ids)
    details = output("docker", "buildx", "imagetools", "inspect", target)
    digest = re.search(r"^Digest:\s+(sha256:[0-9a-f]{64})\s*$", details, re.MULTILINE)
    if not digest:
        raise ValueError(f"{repo}: missing registry digest")
    verify_index(manifest(f"{repo}@{digest[1]}"), repo, ids)
    return f"{target}@{digest[1]}"


def publish(name, directory):
    version = release_version()
    if version == "check" or name not in set(CORE) | set(TOOLS):
        raise ValueError("publication requires a Core release and a known image")
    revision = os.environ["GITHUB_SHA"]
    repo = f"ghcr.io/{REPO}/{name}"
    ids = {}
    for arch in ARCHES:
        path = directory / f"{name}-{arch}.tar"
        run("docker", "image", "load", "--input", str(path))
        ids[arch] = inspect_image(local_name(name, arch), arch, version, revision)
    refs = []
    for arch in ARCHES:
        stage = f"{repo}:build-{os.environ['GITHUB_RUN_ID']}-{os.environ['GITHUB_RUN_ATTEMPT']}-{arch}"
        run("docker", "tag", local_name(name, arch), stage)
        pushed = output("docker", "push", stage)
        match = re.search(r"digest: (sha256:[0-9a-f]{64})\b", pushed)
        if not match:
            raise ValueError(f"{stage}: missing upload digest")
        refs.append(f"{repo}@{match[1]}")
    return promote(repo, version, refs, ids)


if __name__ == "__main__":
    pin = publish(sys.argv[1], Path(sys.argv[2]))
    print(pin)
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
        print(f"Published `{pin}` for linux/amd64 and linux/arm64.", file=summary)
