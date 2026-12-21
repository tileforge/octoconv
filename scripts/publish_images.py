"""Promote two tested native Docker archives into one versioned GHCR image."""

import json
import os
from pathlib import Path
import re
import subprocess
import sys

from release_images import ARCHES, CORE, REPO, TAG, TOOLS, inspect_image, local_name, output, run

DIGEST = re.compile(r"sha256:[0-9a-f]{64}")


def source_run():
    if (os.environ["GITHUB_EVENT_NAME"] != "workflow_run"
            or os.environ["GITHUB_REPOSITORY"] != REPO
            or os.environ["GITHUB_REF"] != "refs/heads/main"):
        raise ValueError("publication requires a trusted default-branch workflow")
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text())
    source = event["workflow_run"]
    version = source["head_branch"]
    revision = source["head_sha"]
    if (source["event"] != "release" or source["conclusion"] != "success"
            or source["head_repository"]["full_name"] != REPO
            or source["path"] != ".github/workflows/images.yml"
            or source["display_title"] != version
            or not TAG.fullmatch(version) or len(version) > 128
            or not re.fullmatch("[0-9a-f]{40}", revision)):
        raise ValueError("not a successful Core release build")
    return version, revision


def authorize():
    # The build's ref is a lookup hint only. Check it independently against
    # the release, tag and main history before downloading any artifacts.
    version, revision = source_run()
    release = json.loads(output("gh", "api", f"repos/{REPO}/releases/tags/{version}"))
    if release["draft"] or release["prerelease"] or release["tag_name"] != version:
        raise ValueError("expected a published stable release")
    if output("git", "rev-parse", f"refs/tags/{version}^{{commit}}") != revision:
        raise ValueError("release tag does not match the source build")
    run("git", "merge-base", "--is-ancestor", revision, "HEAD")
    return sorted(set(CORE) | set(TOOLS))


def manifest(ref, *, allow_missing=False, remote=False):
    # Buildx bypasses the local manifest list created by docker manifest create.
    command = (["docker", "buildx", "imagetools", "inspect", "--raw", ref] if remote
               else ["docker", "manifest", "inspect", ref])
    result = subprocess.run(command, text=True, capture_output=True)
    if result.returncode == 0:
        return json.loads(result.stdout)
    # A connection or authentication failure gives no evidence that a tag is free.
    if allow_missing and (re.search(r"no such manifest:|manifest unknown", result.stderr, re.IGNORECASE)
                          or result.stderr.strip().endswith(f"{ref}: not found")):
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
        # Recheck after assembly. Concurrent publishers outside this repository
        # must also be excluded by package permissions (see the release guide).
        existing = manifest(target, allow_missing=True, remote=True)
        if existing is None:
            run("docker", "manifest", "push", "--purge", target)
            existing = manifest(target, remote=True)
    # Re-running only failed jobs can safely encounter a matching release.
    verify_index(existing, repo, ids)
    details = output("docker", "buildx", "imagetools", "inspect", target)
    digest = re.search(r"^Digest:\s+(sha256:[0-9a-f]{64})\s*$", details, re.MULTILINE)
    if not digest:
        raise ValueError(f"{repo}: missing registry digest")
    verify_index(manifest(f"{repo}@{digest[1]}"), repo, ids)
    return f"{target}@{digest[1]}"


def publish(name, directory):
    version, revision = source_run()
    if name not in set(CORE) | set(TOOLS):
        raise ValueError("publication requires a known image")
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
    if sys.argv[1:] == ["authorize"]:
        print(json.dumps(authorize()))
        sys.exit(0)
    pin = publish(sys.argv[1], Path(sys.argv[2]))
    print(pin)
    with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
        print(f"Published `{pin}` for linux/amd64 and linux/arm64.", file=summary)
