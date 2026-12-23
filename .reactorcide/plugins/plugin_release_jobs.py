"""Runnerlib lifecycle jobs for the Reactorcide release workflow."""

from __future__ import annotations

import base64
import json
import os
import platform
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile
from pathlib import Path
from typing import Any, Dict, List, Optional

from src.logging import log_stdout
from src.plugins import Plugin, PluginContext, PluginPhase


SEMVER_TAGS_VERSION = "v0.4.0"
BUILDKIT_VERSION = "0.17.3"
GITHUB_API_VERSION = "2022-11-28"
REPOSITORY_PATTERN = re.compile(r"^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
PLATFORM_PATTERN = re.compile(
    r"^(linux|darwin|windows)/(amd64|arm64)$"
)
RELEASE_TAG_PATTERN = re.compile(r"^v[0-9]+\.[0-9]+\.[0-9]+(?:[-+][A-Za-z0-9.-]+)?$")
RELEASE_MARKER_PREFIX = "<!-- reactorcide-release-source:"
PLATFORMS = (
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("darwin", "amd64"),
    ("darwin", "arm64"),
    ("windows", "amd64"),
    ("windows", "arm64"),
)
# The platforms of each release image. One tag is an index of both.
IMAGE_ARCHITECTURES = ("amd64", "arm64")
MANIFEST_INDEX_TYPES = (
    "application/vnd.oci.image.index.v1+json",
    "application/vnd.docker.distribution.manifest.list.v2+json",
)
VCSSTAR_URL = "https://vcsstar.catalystsquad.com/catalystcommunity/reactorcide.git"
GITHUB_URL = "https://github.com/catalystcommunity/reactorcide.git"
SECRET_ENVIRONMENT_NAMES = (
    "VCSSTAR_GIT_TOKEN",
    "GITHUB_PAT",
    "REGISTRY_PASSWORD",
    "REGISTRY_USER",
)


def _sanitized_environment() -> Dict[str, str]:
    environment = os.environ.copy()
    for name in SECRET_ENVIRONMENT_NAMES:
        environment.pop(name, None)
    return environment


def _run(
    command: List[str],
    *,
    cwd: Path,
    env: Optional[Dict[str, str]] = None,
    capture_output: bool = False,
) -> subprocess.CompletedProcess:
    """Run one command without a command shell."""
    log_stdout(f"Running: {shlex.join(command)}")
    command_environment = env if env is not None else _sanitized_environment()
    return subprocess.run(
        command,
        cwd=cwd,
        env=command_environment,
        check=True,
        text=True,
        capture_output=capture_output,
    )


def _semver_failure(error: subprocess.CalledProcessError) -> RuntimeError:
    """Return a safe error with the captured semver-tags output."""
    output = "\n".join(
        part.strip()
        for part in (error.stdout or "", error.stderr or "")
        if part.strip()
    )
    for name in SECRET_ENVIRONMENT_NAMES:
        value = os.environ.get(name, "")
        if value:
            output = output.replace(value, "***")
    detail = output[-4000:] if output else str(error)
    return RuntimeError(f"semver-tags failed: {detail}")


def _required_environment(name: str) -> str:
    value = os.environ.get(name, "").strip()
    if not value:
        raise RuntimeError(f"{name} is required")
    return value


def _release_repository() -> str:
    repository = _required_environment("REACTORCIDE_REPO")
    if not REPOSITORY_PATTERN.fullmatch(repository):
        raise RuntimeError(
            "REACTORCIDE_REPO must use the OWNER/REPOSITORY format"
        )
    return repository


def _source_sha(code_dir: Path) -> str:
    result = _run(
        ["git", "rev-parse", "HEAD"],
        cwd=code_dir,
        capture_output=True,
    )
    sha = result.stdout.strip()
    if not re.fullmatch(r"[0-9a-f]{40}", sha):
        raise RuntimeError("The checked-out source does not have a valid Git SHA")
    return sha


def _release_marker(source_sha: str) -> str:
    return f"{RELEASE_MARKER_PREFIX}{source_sha} -->"


def _github_request(
    method: str,
    path_or_url: str,
    *,
    payload: Optional[Any] = None,
    content_type: str = "application/vnd.github+json",
) -> Any:
    token = _required_environment("GITHUB_PAT")
    if path_or_url.startswith("https://"):
        url = path_or_url
    else:
        url = f"https://api.github.com{path_or_url}"

    data = None
    if payload is not None:
        if isinstance(payload, bytes):
            data = payload
        else:
            data = json.dumps(payload).encode("utf-8")

    request = urllib.request.Request(
        url,
        data=data,
        method=method,
        headers={
            "Accept": "application/vnd.github+json",
            "Authorization": f"Bearer {token}",
            "Content-Type": content_type,
            "User-Agent": "reactorcide-release",
            "X-GitHub-Api-Version": GITHUB_API_VERSION,
        },
    )
    try:
        with urllib.request.urlopen(request, timeout=120) as response:
            body = response.read()
    except urllib.error.HTTPError as error:
        raise RuntimeError(
            f"GitHub API request failed with status {error.code}: "
            f"{method} {urllib.parse.urlsplit(url).path}"
        ) from error

    if not body:
        return None
    return json.loads(body)


def _find_draft_release(repository: str, source_sha: str) -> Optional[Dict[str, Any]]:
    marker = _release_marker(source_sha)
    encoded_repository = urllib.parse.quote(repository, safe="/")
    for page in range(1, 6):
        releases = _github_request(
            "GET",
            f"/repos/{encoded_repository}/releases?per_page=100&page={page}",
        )
        if not isinstance(releases, list):
            raise RuntimeError("GitHub returned an invalid release list")
        for release in releases:
            if release.get("draft") and marker in (release.get("body") or ""):
                return release
        if len(releases) < 100:
            break
    return None


def _release_for_source(code_dir: Path) -> Optional[Dict[str, Any]]:
    repository = _release_repository()
    source_sha = _source_sha(code_dir)
    return _find_draft_release(repository, source_sha)


def _download_archive_binary(
    *,
    url: str,
    member_name: str,
    destination: Path,
) -> Path:
    destination.parent.mkdir(parents=True, exist_ok=True)
    archive_path = destination.parent / f"{destination.name}.tar.gz"
    log_stdout(f"Downloading {destination.name}")
    request = urllib.request.Request(
        url,
        headers={"User-Agent": "reactorcide-release"},
    )
    with urllib.request.urlopen(request, timeout=300) as response:
        archive_path.write_bytes(response.read())

    with tarfile.open(archive_path, "r:gz") as archive:
        member = next(
            (
                candidate
                for candidate in archive.getmembers()
                if candidate.isfile()
                and (
                    candidate.name == member_name
                    or candidate.name.endswith(f"/{member_name}")
                )
            ),
            None,
        )
        if member is None:
            raise RuntimeError(
                f"Archive does not contain the required file: {member_name}"
            )
        source = archive.extractfile(member)
        if source is None:
            raise RuntimeError(f"Cannot read archive member: {member_name}")
        with destination.open("wb") as output:
            shutil.copyfileobj(source, output)

    destination.chmod(0o755)
    archive_path.unlink(missing_ok=True)
    return destination


def _install_semver_tags() -> Path:
    return _download_archive_binary(
        url=(
            "https://github.com/catalystcommunity/semver-tags/releases/download/"
            f"{SEMVER_TAGS_VERSION}/semver-tags.tar.gz"
        ),
        member_name="semver-tags",
        destination=Path("/tmp/reactorcide-release-tools/semver-tags"),
    )


def _install_buildctl() -> Path:
    return _download_archive_binary(
        url=(
            "https://github.com/moby/buildkit/releases/download/"
            f"v{BUILDKIT_VERSION}/buildkit-v{BUILDKIT_VERSION}.linux-amd64.tar.gz"
        ),
        member_name="bin/buildctl",
        destination=Path("/tmp/reactorcide-release-tools/buildctl"),
    )


def _git_push_environment(code_dir: Path) -> Dict[str, str]:
    """Build an environment that lets Git authenticate without exposing a token."""
    for flags in ([], ["--push"]):
        result = _run(
            ["git", "remote", "get-url", *flags, "--all", "origin"],
            cwd=code_dir, capture_output=True,
        )
        if result.stdout.splitlines() != [VCSSTAR_URL]:
            raise RuntimeError("The release requires the Reactorcide VCSStar origin")
    if _required_environment("REACTORCIDE_CI_SOURCE_URL") != VCSSTAR_URL:
        raise RuntimeError("The trusted CI checkout must use Reactorcide on VCSStar")
    sha = _source_sha(code_dir)
    main = _run(["git", "ls-remote", "--refs", "origin", "refs/heads/main"],
                cwd=code_dir, capture_output=True)
    if sha != _required_environment("REACTORCIDE_SHA") or main.stdout.split() != [sha, "refs/heads/main"]:
        raise RuntimeError("The release checkout must match the evaluated VCSStar main commit")

    environment = _sanitized_environment()
    environment["VCSSTAR_GIT_TOKEN"] = _required_environment("VCSSTAR_GIT_TOKEN")
    scoped = f"credential.{VCSSTAR_URL}"
    settings = [
        ("credential.helper", ""),
        ("credential.useHttpPath", "true"),
        (f"{scoped}.helper",
         """!f() { if test "$1" = get; then printf 'username=git\\npassword=%s\\n' "$VCSSTAR_GIT_TOKEN"; fi; }; f"""),
        ("http.followRedirects", "false"),
    ]
    environment["GIT_CONFIG_COUNT"] = str(len(settings))
    for index, (key, value) in enumerate(settings):
        environment[f"GIT_CONFIG_KEY_{index}"] = key
        environment[f"GIT_CONFIG_VALUE_{index}"] = value
    environment["GIT_TERMINAL_PROMPT"] = "0"
    return environment


def _release_metadata(
    code_dir: Path,
    *,
    push: bool = False,
) -> Optional[Dict[str, str]]:
    semver_tags = _install_semver_tags()
    command = [str(semver_tags), "run", "--output_json"]
    environment = None
    if push:
        environment = _git_push_environment(code_dir)
    else:
        command.append("--dry_run")
    try:
        result = _run(
            command,
            cwd=code_dir,
            env=environment,
            capture_output=True,
        )
    except subprocess.CalledProcessError as error:
        raise _semver_failure(error) from error
    output_lines = [
        line.strip()
        for line in (result.stdout + "\n" + result.stderr).splitlines()
        if line.strip()
    ]
    for line in reversed(output_lines):
        try:
            metadata = json.loads(line)
        except json.JSONDecodeError:
            continue
        if not isinstance(metadata, dict):
            continue
        if str(metadata.get("New_release_published", "")).lower() != "true":
            return None
        tag = str(metadata.get("New_release_git_tag", ""))
        if not RELEASE_TAG_PATTERN.fullmatch(tag):
            raise RuntimeError(f"semver-tags returned an invalid release tag: {tag}")
        return {
            "tag": tag,
            "notes": str(metadata.get("New_release_notes", "")).strip(),
        }
    raise RuntimeError("semver-tags did not return release metadata")


def _create_draft_release(
    repository: str,
    source_sha: str,
    metadata: Dict[str, str],
) -> Dict[str, Any]:
    """Create the draft that authorizes a later tag-push release workflow."""
    notes = metadata["notes"] or "Released by Reactorcide CI."
    body = f"{notes}\n\n{_release_marker(source_sha)}"
    encoded_repository = urllib.parse.quote(repository, safe="/")
    return _github_request(
        "POST",
        f"/repos/{encoded_repository}/releases",
        payload={
            "tag_name": metadata["tag"],
            "target_commitish": source_sha,
            "name": metadata["tag"],
            "body": body,
            "draft": True,
            "prerelease": False,
        },
    )


def tag_release(code_dir: Path) -> None:
    """Create a draft release, then push its semver tag with CI credentials."""
    repository = _release_repository()
    source_sha = _source_sha(code_dir)
    metadata = _release_metadata(code_dir)
    if metadata is None:
        log_stdout("No release is required for this source commit")
        return

    _wait_for_github_ref(code_dir, "refs/heads/main", source_sha)
    release = _find_draft_release(repository, source_sha)
    if release:
        if release.get("tag_name") != metadata["tag"]:
            raise RuntimeError(
                "The existing draft release tag does not match semver-tags"
            )
        log_stdout(f"Reusing draft release {release['tag_name']}")
    else:
        release = _create_draft_release(repository, source_sha, metadata)
        log_stdout(f"Created draft release {release['tag_name']}")

    pushed = _release_metadata(code_dir, push=True)
    if pushed is None or pushed["tag"] != metadata["tag"]:
        raise RuntimeError("semver-tags did not push the planned release tag")
    log_stdout(f"Pushed release tag {pushed['tag']}")


def prepare_release(code_dir: Path) -> None:
    """Verify that a CI-created draft authorizes this tag-push release."""
    event_type = _required_environment("REACTORCIDE_EVENT_TYPE")
    if event_type != "tag_created":
        raise RuntimeError("Release preparation requires a tag_created event")

    tag = _required_environment("REACTORCIDE_BRANCH")
    if not RELEASE_TAG_PATTERN.fullmatch(tag):
        raise RuntimeError(f"The pushed tag is not a release tag: {tag}")

    source_sha = _source_sha(code_dir)
    release = _release_for_source(code_dir)
    if release is None:
        raise RuntimeError(
            "No CI-created draft release authorizes this tag and source commit"
        )
    if release.get("tag_name") != tag:
        raise RuntimeError(
            "The pushed tag does not match the CI-created draft release"
        )

    tag_result = _run(
        ["git", "rev-parse", f"refs/tags/{tag}^{{commit}}"],
        cwd=code_dir,
        capture_output=True,
    )
    if tag_result.stdout.strip() != source_sha:
        raise RuntimeError(
            "The pushed tag does not point at the checked-out source commit"
        )
    log_stdout(f"Verified CI-created draft release {tag}")


def _registry_environment() -> Dict[str, str]:
    username = _required_environment("REGISTRY_USER")
    password = _required_environment("REGISTRY_PASSWORD")
    registry = _required_environment("REGISTRY_INTERNAL")

    environment = _sanitized_environment()
    docker_config = Path.home() / ".docker"
    docker_config.mkdir(parents=True, exist_ok=True)
    docker_config.chmod(0o700)
    auth = base64.b64encode(f"{username}:{password}".encode("utf-8")).decode(
        "ascii"
    )
    config_path = docker_config / "config.json"
    config_path.write_text(
        json.dumps({"auths": {registry: {"auth": auth}}}),
        encoding="utf-8",
    )
    config_path.chmod(0o600)
    environment["DOCKER_CONFIG"] = str(docker_config)
    return environment


def _wait_for_buildkit(buildctl: Path, code_dir: Path, env: Dict[str, str]) -> None:
    for _ in range(30):
        result = subprocess.run(
            [str(buildctl), "debug", "info"],
            cwd=code_dir,
            env=env,
            check=False,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        if result.returncode == 0:
            log_stdout("Builder sidecar is ready")
            return
        time.sleep(1)
    raise RuntimeError("Builder sidecar did not become ready")


def _build_and_push(
    buildctl: Path,
    *,
    code_dir: Path,
    context: Path,
    dockerfile: str,
    repository: str,
    tag: str,
    env: Dict[str, str],
) -> None:
    """Build one image for each platform and push the index as tag and latest.

    BuildKit runs the arm64 RUN steps with its own QEMU emulator, so the node
    needs no setup. The compilers do not run emulated: the Go binaries are
    cross-compiled before this call, and egress_proxy/Dockerfile
    cross-compiles.
    """
    platforms = ",".join(f"linux/{arch}" for arch in IMAGE_ARCHITECTURES)
    log_stdout(f"Building and pushing {repository}:{tag} and {repository}:latest ({platforms})")
    _run(
        [
            str(buildctl),
            "build",
            "--frontend",
            "dockerfile.v0",
            "--local",
            f"context={context}",
            "--local",
            f"dockerfile={context}",
            "--opt",
            f"filename={dockerfile}",
            "--opt",
            f"platform={platforms}",
            "--output",
            f'type=image,"name={repository}:{tag},{repository}:latest",push=true',
        ],
        cwd=code_dir,
        env=env,
    )
    _verify_image_platforms(repository, tag)


def _image_platforms(repository: str, tag: str) -> set[str]:
    """Return the platforms of a pushed image index, for example linux/arm64."""
    registry, _, name = repository.partition("/")
    # The internal registry address has no TLS. Reads need no credentials.
    scheme = "http" if re.search(r":\d+$", registry) else "https"
    request = urllib.request.Request(
        f"{scheme}://{registry}/v2/{name}/manifests/{tag}",
        headers={"Accept": ", ".join(MANIFEST_INDEX_TYPES)},
    )
    with urllib.request.urlopen(request, timeout=30) as response:
        document = json.loads(response.read())
    if document.get("mediaType") not in MANIFEST_INDEX_TYPES:
        return set()
    platforms = (item.get("platform") or {} for item in document.get("manifests", []))
    return {f"{item.get('os')}/{item.get('architecture')}" for item in platforms}


def _verify_image_platforms(repository: str, tag: str) -> None:
    """Fail the release when a pushed image does not have every platform."""
    expected = {f"linux/{arch}" for arch in IMAGE_ARCHITECTURES}
    missing = expected - _image_platforms(repository, tag)
    if missing:
        raise RuntimeError(f"{repository}:{tag} has no image for {', '.join(sorted(missing))}")
    log_stdout(f"Verified {repository}:{tag} has {', '.join(sorted(expected))}")


def _build_image_binaries(
    code_dir: Path,
    module: str,
    name: str,
    version: str,
) -> List[Path]:
    """Cross-compile one Go program for each image platform.

    The binaries go into the image build context as NAME-linux-ARCH, which is
    the name that the Dockerfiles in deployment/ copy.
    """
    binaries: List[Path] = []
    for arch in IMAGE_ARCHITECTURES:
        binary = code_dir / "deployment" / f"{name}-linux-{arch}"
        binaries.append(binary)
        _run(
            ["go", "build", "-buildvcs=false", _version_ldflags(version), "-o", str(binary), "."],
            cwd=code_dir / module,
            env=_go_environment("linux", arch),
        )
        _verify_binary_version(
            binary,
            version,
            "linux",
            arch,
            module_dir=code_dir / module,
            build_args=("-buildvcs=false",),
            command_name=name,
        )
    return binaries


# Fallback only; the pinned version lives in webapp/ui/.node-version.
DEFAULT_NODE_VERSION = "22.23.2"


def _node_version(code_dir: Path) -> str:
    """Read the pinned Node version from webapp/ui/.node-version.

    Deliberately the same FILE that plugin_ci_jobs.py reads. The two plugins
    cannot import each other -- runnerlib loads each through
    spec_from_file_location without putting the directory on sys.path -- so a
    constant here would be a second copy of the version, and two copies drift.
    The file is the single source of truth; this is just how to read it.
    """
    version_file = code_dir / "webapp" / "ui" / ".node-version"
    try:
        version = version_file.read_text(encoding="utf-8").strip()
    except OSError:
        return DEFAULT_NODE_VERSION
    return version or DEFAULT_NODE_VERSION


def _build_web_ui(code_dir: Path) -> None:
    """Fetch Node and build the SolidJS SPA into the Go embed directory.

    Mirrors what plugin_ci_jobs.py's test-web job does, minus the tests: this is
    a release path, and the PR workflow already ran them.

    webi comes from runnerbase (runnerlib/Dockerfile.runner). A runner image
    published before webi was added fails here with FileNotFoundError, so that
    is translated into something that names the cause.
    """
    ui_dir = code_dir / "webapp" / "ui"
    environment = os.environ.copy()
    home = Path(environment.get("HOME", "/home/runner"))
    for entry in (home / ".local" / "opt" / "node" / "bin", home / ".local" / "bin"):
        if str(entry) not in environment.get("PATH", "").split(os.pathsep):
            environment["PATH"] = f"{entry}{os.pathsep}{environment.get('PATH', '')}"

    try:
        _run(["webi", f"node@{_node_version(code_dir)}"], cwd=Path("/tmp"), env=environment)
    except FileNotFoundError as error:
        raise RuntimeError(
            "webi is not installed in this runner image, so the pinned Node "
            "toolchain cannot be fetched to build the web UI. Publish a "
            "runnerbase built from a Dockerfile that installs webi (see "
            "runnerlib/Dockerfile.runner) and re-run."
        ) from error

    _run(["npm", "ci"], cwd=ui_dir, env=environment)
    _run(["npm", "run", "build"], cwd=ui_dir, env=environment)


def _release_version(tag: str) -> str:
    """Return the version to link into the binaries for this release tag.

    The tag is re-validated here even though prepare_release already checked
    it, because this value is spliced into a linker flag. _run never uses a
    shell, so there is no shell injection to worry about, but a tag containing
    a space would still split into extra -ldflags tokens and hand the linker
    arguments nobody wrote.
    """
    if not RELEASE_TAG_PATTERN.fullmatch(tag):
        raise RuntimeError(f"Not a release tag: {tag}")
    return tag.removeprefix("v")


def _version_ldflags(version: str) -> str:
    """Return the -ldflags argument for a release build.

    -X main.Version stamps the version the binary reports; -w -s drop the DWARF
    tables and the symbol table, which the web image build already did and the
    others now do too, so every released binary is built the same way.
    """
    return f"-ldflags=-X main.Version={version} -w -s"


def _host_platform() -> tuple[str, str]:
    """Return the runner's own GOOS/GOARCH, for deciding what can be executed."""
    machine = platform.machine().lower()
    arch = {
        "x86_64": "amd64",
        "amd64": "amd64",
        "aarch64": "arm64",
        "arm64": "arm64",
    }.get(machine, machine)
    return ("windows" if os.name == "nt" else sys.platform), arch


def _linked_version_assignments(go_version_output: str) -> Optional[List[str]]:
    """Return the -X assignments recorded in a binary, or None if it records none.

    `go version -m` reads a binary's build settings whatever GOOS/GOARCH it was
    built for, and prints the linker flags as one tab-separated field with the
    whole value quoted:

        build\t-ldflags="-X main.Version=1.2.3 -w -s"

    The quotes have to come off before the value is split, or the entire flag
    string comes back as one token and every comparison against it fails. The
    -X forms the Go linker accepts are then normalised to their assignment, so
    a caller can compare one for exact equality rather than by substring.

    Returns None -- NOT an error -- when the binary records no linker flags.
    Go omits -ldflags (and -gcflags, and -asmflags) from build settings
    whenever -trimpath is set, because those flags can contain local paths, and
    the CLI asset builds use -trimpath.
    """
    for line in go_version_output.splitlines():
        fields = line.strip().split("\t")
        if len(fields) != 2 or fields[0] != "build":
            continue
        setting = fields[1]
        if not setting.startswith("-ldflags="):
            continue
        value = setting[len("-ldflags="):]
        if len(value) >= 2 and value[0] == '"' and value[-1] == '"':
            value = value[1:-1]
        tokens = shlex.split(value)
        assignments: List[str] = []
        index = 0
        while index < len(tokens):
            token = tokens[index]
            if token == "-X" and index + 1 < len(tokens):
                assignments.append(tokens[index + 1])
                index += 2
                continue
            if token.startswith("-X="):
                assignments.append(token[len("-X="):])
            elif token.startswith("-X") and len(token) > 2:
                assignments.append(token[len("-X"):])
            index += 1
        return assignments
    return None


def _run_version_command(
    binary: Path,
    version: str,
    command_name: str,
) -> None:
    """Execute a binary and require --version to print exactly what is expected."""
    expected_output = f"{command_name} {version}"
    result = _run([str(binary), "--version"], cwd=binary.parent, capture_output=True)
    actual_output = result.stdout.strip()
    if actual_output != expected_output:
        raise RuntimeError(
            f"{binary.name} --version printed {actual_output!r}, "
            f"expected {expected_output!r}"
        )


def _verify_binary_version(
    binary: Path,
    version: str,
    os_name: str,
    arch: str,
    *,
    module_dir: Path,
    build_args: tuple = (),
    command_name: str = "reactorcide",
) -> None:
    """Confirm a release build reports the version being released.

    This exists because getting it wrong is SILENT. A dropped -X flag, a
    renamed main.Version, a version read from the wrong place: every one of
    those still produces a binary that builds, installs, and runs, and only
    admits to being "dev" when somebody finally asks it -- long after the
    release is published.

    Two checks run, and between them every release job verifies by EXECUTION:

      * The artifact's own linker flags, when it records them. Go omits
        -ldflags from build settings whenever -trimpath is set, so this covers
        the image builds but not the CLI assets.

      * A binary that runs on THIS runner, built from the same source with the
        same flags, is executed and its --version compared exactly. When the
        target is the runner's own platform that binary is the artifact itself,
        which proves the whole chain end to end. Otherwise a host-platform twin
        is built from the same arguments and run instead: that proves the flags
        this job computed produce the right version, which is the failure worth
        catching, since one code path builds all six platforms.

    An earlier version of this searched the cross-compiled binary for the
    version string instead of building a twin. That check was removed because
    it does not work: a binary built with -X main.Version=9.9.9 still contains
    the bytes "1.2.3" somewhere -- a dependency pinned at that version is
    enough -- so it reported success for an artifact stamped with the wrong
    version. A check that passes when it should fail is worse than no check.
    """
    expected_assignment = f"main.Version={version}"
    result = _run(
        ["go", "version", "-m", str(binary)],
        cwd=binary.parent,
        capture_output=True,
    )
    assignments = _linked_version_assignments(result.stdout)
    if assignments is not None and expected_assignment not in assignments:
        # Exact equality, not a substring test: main.Version=1.2.3 is a prefix
        # of main.Version=1.2.30, and a check that accepts the wrong version is
        # worse than no check.
        raise RuntimeError(
            f"{binary.name} was not linked with -X {expected_assignment}; "
            f"go version -m reports {assignments or 'no -X assignments'}"
        )

    if (os_name, arch) == _host_platform():
        _run_version_command(binary, version, command_name)
        log_stdout(
            f"Verified {binary.name} --version reports {command_name} {version}"
        )
        return

    twin_dir = Path(tempfile.mkdtemp(prefix="reactorcide-version-check-"))
    try:
        twin = twin_dir / f"{binary.stem}-hostcheck"
        _run(
            ["go", "build", *build_args, _version_ldflags(version), "-o", str(twin), "."],
            cwd=module_dir,
            env=_go_environment(),
        )
        _run_version_command(twin, version, command_name)
    finally:
        shutil.rmtree(twin_dir, ignore_errors=True)
    log_stdout(
        f"Verified the {os_name}/{arch} build flags produce "
        f"{command_name} {version} (the artifact itself cannot be run here)"
    )


def _go_environment(
    os_name: Optional[str] = None,
    arch: Optional[str] = None,
) -> Dict[str, str]:
    environment = _sanitized_environment()
    home = Path(environment.get("HOME", "/home/runner"))
    environment["GOPATH"] = str(home / ".cache" / "go")
    environment["GOCACHE"] = str(home / ".cache" / "go-build")
    environment["GOMODCACHE"] = str(home / ".cache" / "go-mod")
    if os_name:
        environment["GOOS"] = os_name
    if arch:
        environment["GOARCH"] = arch
    if os_name or arch:
        environment["CGO_ENABLED"] = "0"
    return environment


def build_release_images(code_dir: Path) -> None:
    """Build one selected image group and push its release tags."""
    release = _release_for_source(code_dir)
    if release is None:
        log_stdout("No draft release exists; skipping image build")
        return

    target = _required_environment("REACTORCIDE_RELEASE_IMAGE")
    tag = str(release["tag_name"])
    version = _release_version(tag)
    registry = _required_environment("REGISTRY_INTERNAL")
    environment = _registry_environment()
    buildctl = _install_buildctl()
    _wait_for_buildkit(buildctl, code_dir, environment)

    if target == "runnerbase":
        _build_and_push(
            buildctl,
            code_dir=code_dir,
            context=code_dir / "runnerlib",
            dockerfile="Dockerfile.runner",
            repository=f"{registry}/public/reactorcide/runnerbase",
            tag=tag,
            env=environment,
        )
        return

    if target == "coordinator-worker":
        # This one program is both the coordinator and the worker image, so
        # `serve` and `worker` report the version that is stamped here.
        binaries = _build_image_binaries(code_dir, "coordinator_api", "reactorcide", version)
        try:
            for image in ("coordinator", "worker"):
                _build_and_push(
                    buildctl,
                    code_dir=code_dir,
                    context=code_dir / "deployment",
                    dockerfile=f"Dockerfile.{image}",
                    repository=f"{registry}/public/reactorcide/{image}",
                    tag=tag,
                    env=environment,
                )
        finally:
            for binary in binaries:
                binary.unlink(missing_ok=True)
        return

    if target == "egress":
        # The egress proxy image (egress_proxy/, docs/egress-proxy.md): the
        # Rust proxy and the network helper of job pods. Its Dockerfile
        # builds both inside BuildKit, so the job needs no Rust toolchain.
        # A cold release build of the Rust proxy (wasmtime) takes longer than
        # the other images, so it has its own node with a longer timeout and
        # more resources (.reactorcide/jobs/release-image-egress.yaml).
        egress_context = code_dir / "egress_proxy"
        if not (egress_context / "Dockerfile").is_file():
            raise RuntimeError(
                "egress_proxy/Dockerfile is missing; the egress image cannot be built"
            )
        _build_and_push(
            buildctl,
            code_dir=code_dir,
            context=egress_context,
            dockerfile="Dockerfile",
            repository=f"{registry}/public/reactorcide/egress",
            tag=tag,
            env=environment,
        )
        return

    if target == "web":
        # Build the SPA FIRST. It compiles into the binary through go:embed, so
        # without this the release ships a binary that either fails to compile
        # (`pattern all:dist: no matching files found`) or, worse, compiles
        # against the committed placeholder and serves every page as a 503
        # "the web UI has not been built" -- a green release with a dead UI.
        _build_web_ui(code_dir)

        binaries = _build_image_binaries(code_dir, "webapp", "reactorcide-web", version)
        try:
            _build_and_push(
                buildctl,
                code_dir=code_dir,
                context=code_dir / "deployment",
                dockerfile="Dockerfile.web",
                repository=f"{registry}/public/reactorcide/web",
                tag=tag,
                env=environment,
            )
        finally:
            for binary in binaries:
                binary.unlink(missing_ok=True)
        return

    raise RuntimeError(f"Unknown release image target: {target}")


def _platform() -> tuple[str, str]:
    value = _required_environment("REACTORCIDE_RELEASE_PLATFORM")
    if not PLATFORM_PATTERN.fullmatch(value):
        raise RuntimeError(f"Unsupported release platform: {value}")
    return tuple(value.split("/", 1))


def _release_asset_path(code_dir: Path, version: str, os_name: str, arch: str) -> Path:
    release_dir = Path("/tmp/reactorcide-release")
    release_dir.mkdir(parents=True, exist_ok=True)
    binary_name = "reactorcide.exe" if os_name == "windows" else "reactorcide"
    binary_path = release_dir / binary_name
    environment = _go_environment(os_name, arch)
    _run(
        [
            "go",
            "build",
            "-buildvcs=false",
            "-trimpath",
            _version_ldflags(version),
            "-o",
            str(binary_path),
            ".",
        ],
        cwd=code_dir / "coordinator_api",
        env=environment,
    )
    # Before the binary is archived and uploaded: an asset that reports the
    # wrong version is not recallable once it is attached to a release.
    _verify_binary_version(
        binary_path,
        version,
        os_name,
        arch,
        module_dir=code_dir / "coordinator_api",
        build_args=("-buildvcs=false", "-trimpath"),
    )

    archive_stem = f"reactorcide-{version}-{os_name}-{arch}"
    if os_name == "windows":
        archive_path = release_dir / f"{archive_stem}.zip"
        with zipfile.ZipFile(
            archive_path,
            "w",
            compression=zipfile.ZIP_DEFLATED,
        ) as archive:
            archive.write(binary_path, arcname=binary_name)
    else:
        archive_path = release_dir / f"{archive_stem}.tar.gz"
        with tarfile.open(archive_path, "w:gz") as archive:
            archive.add(binary_path, arcname=binary_name)
    binary_path.unlink()
    return archive_path


def _upload_release_asset(
    repository: str,
    release: Dict[str, Any],
    asset_path: Path,
) -> None:
    release_id = int(release["id"])
    encoded_repository = urllib.parse.quote(repository, safe="/")
    assets = _github_request(
        "GET",
        f"/repos/{encoded_repository}/releases/{release_id}/assets?per_page=100",
    )
    for asset in assets:
        if asset.get("name") == asset_path.name:
            _github_request(
                "DELETE",
                f"/repos/{encoded_repository}/releases/assets/{int(asset['id'])}",
            )

    upload_url = str(release["upload_url"]).split("{", 1)[0]
    upload_url = f"{upload_url}?{urllib.parse.urlencode({'name': asset_path.name})}"
    _github_request(
        "POST",
        upload_url,
        payload=asset_path.read_bytes(),
        content_type="application/octet-stream",
    )
    log_stdout(f"Uploaded release asset {asset_path.name}")


def build_release_cli(code_dir: Path) -> None:
    """Build and upload one CLI platform archive."""
    repository = _release_repository()
    release = _release_for_source(code_dir)
    if release is None:
        log_stdout("No draft release exists; skipping CLI build")
        return

    os_name, arch = _platform()
    version = _release_version(str(release["tag_name"]))
    asset_path = _release_asset_path(
        code_dir,
        version,
        os_name,
        arch,
    )
    _upload_release_asset(repository, release, asset_path)


def _expected_asset_names(tag: str) -> set[str]:
    version = tag.removeprefix("v")
    names = set()
    for os_name, arch in PLATFORMS:
        suffix = "zip" if os_name == "windows" else "tar.gz"
        names.add(f"reactorcide-{version}-{os_name}-{arch}.{suffix}")
    return names


def _wait_for_github_ref(code_dir: Path, ref: str, sha: str) -> None:
    deadline = time.monotonic() + 45 * 60
    while True:
        result = _run(["git", "ls-remote", "--refs", GITHUB_URL, ref],
                      cwd=code_dir, capture_output=True)
        if result.stdout.split() == [sha, ref]:
            return
        if ref.startswith("refs/tags/") and result.stdout.strip():
            raise RuntimeError(f"GitHub {ref} points at another commit")
        if time.monotonic() >= deadline:
            raise RuntimeError(f"GitHub has not mirrored {ref} at {sha}")
        time.sleep(10)


def publish_release(code_dir: Path) -> None:
    """Publish the draft after all image and CLI jobs succeed."""
    repository = _release_repository()
    release = _release_for_source(code_dir)
    if release is None:
        log_stdout("No draft release exists; nothing to publish")
        return

    release_id = int(release["id"])
    encoded_repository = urllib.parse.quote(repository, safe="/")
    assets = _github_request(
        "GET",
        f"/repos/{encoded_repository}/releases/{release_id}/assets?per_page=100",
    )
    actual_names = {str(asset.get("name")) for asset in assets}
    missing_names = sorted(
        _expected_asset_names(str(release["tag_name"])) - actual_names
    )
    if missing_names:
        raise RuntimeError(
            "The draft release is missing required assets: "
            + ", ".join(missing_names)
        )

    _wait_for_github_ref(code_dir, f"refs/tags/{release['tag_name']}", _source_sha(code_dir))
    published = _github_request(
        "PATCH",
        f"/repos/{encoded_repository}/releases/{release_id}",
        payload={"draft": False},
    )
    log_stdout(f"Published release {published['tag_name']}")


RELEASE_JOBS = {
    "tag": tag_release,
    "prepare": prepare_release,
    "images": build_release_images,
    "cli": build_release_cli,
    "publish": publish_release,
}


class ReactorcideReleaseJobsPlugin(Plugin):
    """Run one selected release job after source preparation."""

    def __init__(self):
        super().__init__(name="reactorcide_release_jobs", priority=60)

    def supported_phases(self):
        return [PluginPhase.POST_SOURCE_PREP]

    def execute(self, context: PluginContext) -> None:
        if context.phase != PluginPhase.POST_SOURCE_PREP:
            return

        job_name = os.environ.get("REACTORCIDE_RELEASE_JOB", "").strip()
        if not job_name:
            return
        job = RELEASE_JOBS.get(job_name)
        if job is None:
            names = ", ".join(sorted(RELEASE_JOBS))
            raise RuntimeError(
                f"Unknown REACTORCIDE_RELEASE_JOB '{job_name}'. "
                f"Valid jobs: {names}"
            )

        code_dir = Path(context.config.code_dir)
        if not code_dir.is_dir():
            raise RuntimeError(f"Code directory does not exist: {code_dir}")

        log_stdout(f"Starting release lifecycle job: {job_name}")
        job(code_dir)
        log_stdout(f"Completed release lifecycle job: {job_name}")
