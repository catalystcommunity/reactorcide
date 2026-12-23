"""
Workflow orchestration utilities for Reactorcide.

This module provides functions for:
- Triggering follow-up jobs (workflow orchestration)
- Querying git information (changed files, branch info)
- Checking job state (is another job running?)
- Getting previous job results

These utilities enable jobs to orchestrate multi-step workflows where
one job can trigger subsequent jobs based on conditions, results, or state.
"""

import http.client
import json
import os
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from pathlib import Path
from typing import Dict, List, Optional, Any
from dataclasses import dataclass, asdict, field


# How long to repeat a trigger submission that got no answer.
SUBMIT_RETRY_SECONDS = 300.0
# How many times to send a submission that the coordinator answers with 500.
SUBMIT_SERVER_ERROR_ATTEMPTS = 3


@dataclass
class JobTrigger:
    """
    Represents a job to be triggered as part of a workflow.

    Attributes:
        job_name: Name of the job to trigger
        depends_on: List of job names this job depends on (optional)
        condition: Condition for triggering ("all_success", "any_failed", "always")
        env: Environment variables to pass to the job
        source_type: Source type (git, copy, none)
        source_url: URL of source code (for git)
        source_ref: Git ref (branch, tag, commit)
        ci_source_type: CI source type (git, copy, none)
        ci_source_url: URL of trusted CI code
        ci_source_ref: Git ref for CI code
        container_image: Container image to use for job
        job_command: Command to run in the job
        priority: Job priority (higher = more important)
        timeout: Job timeout in seconds
        image_pull_secrets: Names of Kubernetes Secrets that permit the image
            pull. Names only, never credential values.
        code_dir: Container path where source code is mounted or checked out
        job_dir: Container path runnerlib treats as the job directory
        working_dir: Raw process working directory
        run_as_user: Container user for deployed workers
        run_as_administrator: run_as.administrator (Windows VM jobs only);
            None means not set and is omitted from the payload
        for_each: Values that expand this trigger into one job per value
        item_var: Environment variable name for the current for_each value
        worker_class: Worker policy class for the job
        characteristics: Worker routing characteristics for the job
        resources: CPU and memory requests and limits for the job
        disable_run_local: Whether local execution is prohibited
        run_local: Local-only execution settings
        quarantine_policy: "report" or "ignore_quarantined" (see eval.JobConfig)
    """
    job_name: str
    depends_on: List[str] = field(default_factory=list)
    condition: str = "all_success"
    env: Dict[str, str] = field(default_factory=dict)
    source_type: Optional[str] = None
    source_url: Optional[str] = None
    source_ref: Optional[str] = None
    ci_source_type: Optional[str] = None
    ci_source_url: Optional[str] = None
    ci_source_ref: Optional[str] = None
    container_image: Optional[str] = None
    job_command: Optional[str] = None
    priority: Optional[int] = None
    timeout: Optional[int] = None
    capabilities: Optional[List[str]] = None
    # Kubernetes Secret NAMES for pulling the job image - never credentials.
    image_pull_secrets: Optional[List[str]] = None
    code_dir: Optional[str] = None
    job_dir: Optional[str] = None
    working_dir: Optional[str] = None
    run_as_user: Optional[str] = None
    run_as_administrator: Optional[bool] = None
    for_each: Optional[List[Any]] = None
    item_var: Optional[str] = None
    worker_class: Optional[str] = None
    characteristics: Optional[Dict[str, Any]] = None
    resources: Optional[Dict[str, Any]] = None
    disable_run_local: Optional[bool] = None
    run_local: Optional[Dict[str, Any]] = None
    quarantine_policy: Optional[str] = None
    # Set by the eval from the job's `if:`: skip=True means the predicates are
    # false for this event (the coordinator creates a skipped node);
    # decision_reasons explains the verdict either way.
    skip: Optional[bool] = None
    decision_reasons: Optional[List[Dict[str, Any]]] = None

    def to_dict(self) -> Dict[str, Any]:
        """Convert to dictionary, excluding None values."""
        return {k: v for k, v in asdict(self).items() if v is not None}


class _SecureRedirectHandler(urllib.request.HTTPRedirectHandler):
    """Reject a redirect that would send a credential without TLS."""

    def __init__(self, allow_insecure_transport: bool):
        self._allow_insecure_transport = allow_insecure_transport

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        scheme = urllib.parse.urlparse(newurl).scheme.lower()
        if scheme not in {"http", "https"}:
            raise urllib.error.URLError("redirect uses an unsupported transport")
        if scheme != "https" and not self._allow_insecure_transport:
            raise urllib.error.URLError("redirect would use a transport without TLS")
        # urllib copies the Authorization header (the job token) to the
        # redirect target. Never follow a redirect to another origin.
        current = urllib.parse.urlparse(req.full_url)
        target = urllib.parse.urlparse(newurl)
        if (target.scheme.lower(), target.netloc.lower()) != (current.scheme.lower(), current.netloc.lower()):
            raise urllib.error.URLError("redirect to another host is refused")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


# The most changed files one eval result carries. The total stays exact.
CHANGED_FILES_LIMIT = 10000


class WorkflowContext:
    """
    Context for workflow execution, providing access to environment,
    job state, and trigger mechanisms.
    """

    def __init__(self, triggers_file: str = "/job/triggers.json", allow_insecure_transport: bool = False):
        self.triggers_file = Path(triggers_file)
        self.output_file = Path(os.getenv("RC_WF_OUTPUT_FILE", "/job/workflow-output.json"))
        self.vars_file = Path(os.getenv("RC_WF_VARS_FILE", "/job/workflow-vars.json"))
        self.triggers: List[JobTrigger] = []
        self._coordinator_url = os.getenv("REACTORCIDE_COORDINATOR_URL")
        self._api_token = os.getenv("REACTORCIDE_API_TOKEN")
        self._job_id = os.getenv("REACTORCIDE_JOB_ID")
        self._workflow_id = os.getenv("RC_WF_ID")
        # An eval of a CI event uses the event ID as its operation ID, so a
        # retried eval of the same event is the same operation and reuses the
        # workflows the first eval made. Other callers get a fresh ID.
        self._trigger_operation_id = os.getenv("REACTORCIDE_EVENT_ID") or str(uuid.uuid4())
        self._allow_insecure_transport = allow_insecure_transport

    @property
    def api_configured(self) -> bool:
        """Whether results can go to the coordinator API (not a local run)."""
        return bool(self._coordinator_url and self._api_token and self._job_id)

    @property
    def job_id(self) -> Optional[str]:
        """Get current job ID from environment."""
        return self._job_id

    @staticmethod
    def _env(name: str) -> Optional[str]:
        value = os.getenv(name, "").strip()
        return value or None

    def _is_pull_request(self) -> bool:
        return bool(self._env("REACTORCIDE_PR_NUMBER")) or (
            (self._env("REACTORCIDE_EVENT_TYPE") or "").startswith("pull_request")
        )

    def _is_tag(self) -> bool:
        return self._env("REACTORCIDE_EVENT_TYPE") == "tag_created"

    @property
    def branch(self) -> Optional[str]:
        """The branch of the code under test.

        REACTORCIDE_GIT_BRANCH wins when it is set (a local run). Else, for a
        pull request, the head branch (REACTORCIDE_HEAD_REF, then
        REACTORCIDE_PR_REF). It is not the target branch: a pull request into
        main does not give "main". For a push, REACTORCIDE_BRANCH. For a tag,
        None (see ref).
        """
        explicit = self._env("REACTORCIDE_GIT_BRANCH")
        if explicit:
            return explicit
        if self._is_pull_request():
            return self._env("REACTORCIDE_HEAD_REF") or self._env("REACTORCIDE_PR_REF")
        if self._is_tag():
            return None
        return self._env("REACTORCIDE_BRANCH")

    @property
    def commit(self) -> Optional[str]:
        """The commit SHA of the code under test.

        REACTORCIDE_GIT_COMMIT wins when it is set, else REACTORCIDE_SHA.
        """
        return self._env("REACTORCIDE_GIT_COMMIT") or self._env("REACTORCIDE_SHA")

    @property
    def ref(self) -> Optional[str]:
        """The full git ref of the code under test.

        REACTORCIDE_GIT_REF wins when it is set. Else refs/tags/<tag> for a
        tag event, refs/heads/<head branch> for a pull request (a branch of
        the head repository, which can be a fork), and refs/heads/<branch>
        for a push. None when the job environment has no branch.
        """
        explicit = self._env("REACTORCIDE_GIT_REF")
        if explicit:
            return explicit
        if self._is_tag():
            tag = self._env("REACTORCIDE_BRANCH")
            return f"refs/tags/{tag}" if tag else None
        name = self.branch
        if not name:
            return None
        if name.startswith("refs/"):
            return name
        return f"refs/heads/{name}"

    @property
    def workflow_id(self) -> Optional[str]:
        """Get current workflow ID from environment."""
        return self._workflow_id

    def workflow_vars(self) -> Dict[str, Any]:
        """Load current workflow variables from RC_WF_VARS_FILE."""
        inline = os.getenv("RC_WF_VARS_JSON")
        if inline:
            try:
                data = json.loads(inline)
                return data if isinstance(data, dict) else {}
            except json.JSONDecodeError:
                return {}
        if not self.vars_file.exists():
            return {}
        try:
            with open(self.vars_file, "r") as f:
                data = json.load(f)
            return data if isinstance(data, dict) else {}
        except (OSError, json.JSONDecodeError):
            return {}

    def trigger_job(
        self,
        job_name: str,
        env: Optional[Dict[str, str]] = None,
        depends_on: Optional[List[str]] = None,
        condition: str = "all_success",
        **kwargs
    ) -> None:
        """
        Trigger a follow-up job.

        Args:
            job_name: Name of the job to trigger
            env: Environment variables to pass to the job
            depends_on: List of job names this job depends on
            condition: Condition for triggering ("all_success", "any_failed", "always")
            **kwargs: Additional job parameters (source_url, source_ref, container_image, etc.)

        Example:
            ctx.trigger_job("deploy", env={"TARGET": "staging"}, depends_on=["test", "build"])
        """
        trigger = JobTrigger(
            job_name=job_name,
            env=env or {},
            depends_on=depends_on or [],
            condition=condition,
            **kwargs
        )
        self.triggers.append(trigger)
        print(f"✓ Scheduled job: {job_name}", file=sys.stderr)

    def set_workflow_var(self, key: str, value: Any) -> None:
        """
        Set a workflow variable for future jobs.

        The coordinator merges variables after this job completes. If two jobs
        set the same key to different values, the workflow fails instead of
        choosing a winner implicitly.
        """
        self._write_workflow_output("vars", key, value)

    def set_workflow_output(self, key: str, value: Any) -> None:
        """
        Set a node-scoped workflow output.

        The coordinator stores this as "<job_name>.<key>" for future jobs.
        """
        self._write_workflow_output("outputs", key, value)

    def _write_workflow_output(self, section: str, key: str, value: Any) -> None:
        if not key:
            raise ValueError("workflow output key is required")
        self.output_file.parent.mkdir(parents=True, exist_ok=True)
        data: Dict[str, Dict[str, Any]] = {"vars": {}, "outputs": {}}
        if self.output_file.exists():
            try:
                with open(self.output_file, "r") as f:
                    existing = json.load(f)
                if isinstance(existing, dict):
                    for name in ("vars", "outputs"):
                        if isinstance(existing.get(name), dict):
                            data[name] = existing[name]
            except (OSError, json.JSONDecodeError):
                pass
        data[section][key] = value
        with open(self.output_file, "w") as f:
            json.dump(data, f, indent=2)

    def submit_job(
        self,
        job_name: str,
        env: Optional[Dict[str, str]] = None,
        **kwargs
    ) -> None:
        """
        Alias for trigger_job() for backward compatibility.

        Args:
            job_name: Name of the job to submit
            env: Environment variables to pass to the job
            **kwargs: Additional job parameters
        """
        self.trigger_job(job_name, env=env, **kwargs)

    def flush_triggers(self) -> None:
        """
        Write accumulated triggers to the triggers file, then attempt
        to submit them via the coordinator API if credentials are available.

        On successful API submission, the triggers file is deleted to prevent
        the worker from creating duplicate jobs via the file-based path.

        This is called automatically at the end of job execution,
        but can be called manually if needed.
        """
        if not self.triggers:
            return

        # Create the triggers file directory if it doesn't exist
        self.triggers_file.parent.mkdir(parents=True, exist_ok=True)

        # Load existing triggers if file exists
        existing_triggers = []
        if self.triggers_file.exists():
            try:
                with open(self.triggers_file, 'r') as f:
                    data = json.load(f)
                    existing_triggers = data.get("jobs", [])
            except (json.JSONDecodeError, KeyError):
                pass

        # Append new triggers
        all_triggers = existing_triggers + [t.to_dict() for t in self.triggers]

        # Build trigger data
        trigger_data = {
            "type": "trigger_job",
            "operation_id": self._trigger_operation_id,
            "trigger_type": "runnerlib",
            "jobs": all_triggers
        }

        # Always write to file first (fallback for run-local, VM deployments)
        with open(self.triggers_file, 'w') as f:
            json.dump(trigger_data, f, indent=2)

        print(f"✓ Wrote {len(self.triggers)} job trigger(s) to {self.triggers_file}", file=sys.stderr)

        # If API credentials are available, also submit via API
        if self._submit_triggers_via_api(trigger_data):
            # API submission succeeded — delete triggers.json to prevent
            # the worker from creating duplicate jobs via the file-based path
            try:
                self.triggers_file.unlink()
                print("✓ Triggers submitted via API, removed triggers.json", file=sys.stderr)
            except OSError:
                pass

    def flush_workflow_batches(
        self,
        batches: List[Dict[str, Any]],
        changed_ci_paths: Optional[List[str]] = None,
        policy_candidates: Optional[Dict[str, List[Dict[str, Any]]]] = None,
        decisions: Optional[List[Dict[str, Any]]] = None,
        changed_files: Optional[List[str]] = None,
    ) -> None:
        """Write and submit triggers grouped into named workflows.

        Each batch is ``{"name": str, "jobs": List[JobTrigger]}``. One event
        can produce several independently named workflows, so this emits the
        multi-workflow trigger form the coordinator understands:
        ``{"type": "trigger_job", "workflows": [{"name", "jobs": [...]}]}``.

        As with flush_triggers, the file is written first (fallback for
        run-local and VM deployments) and then submitted via the coordinator
        API when credentials are available; on success the file is removed so
        the worker does not also create jobs from it.
        """
        if not batches and not policy_candidates and not decisions:
            return

        self.triggers_file.parent.mkdir(parents=True, exist_ok=True)

        def workflow_payload(batch: Dict[str, Any], include_authority: bool = True) -> Dict[str, Any]:
            item = {
                "id": batch.get("id", ""),
                "name": batch["name"],
                "source_file": batch.get("source_file", ""),
                "dependency_paths": batch.get("dependency_paths", []),
                "event_matched": batch.get("event_matched", False),
                "explicit_id": batch.get("explicit_id", False),
                "vars": batch.get("vars", {}),
                "jobs": [t.to_dict() for t in batch["jobs"]],
            }
            if batch.get("status_context"):
                # Optional extra commit status (YAML status.context). Not an
                # authority field: the coordinator validates it again.
                item["status_context"] = batch["status_context"]
            # Optional owners and contact (YAML owners/contact). Facts, not
            # authority: the coordinator uses them only from the trusted base
            # definition and validates them again.
            if batch.get("owners"):
                item["owners"] = batch["owners"]
            if batch.get("contact"):
                item["contact"] = batch["contact"]
            if include_authority:
                item.update({
                    "ci_origin": batch.get("ci_origin", "base"),
                    "ci_repository": batch.get("ci_repository", ""),
                    "ci_sha": batch.get("ci_sha", ""),
                    "execution_profile": batch.get("execution_profile", "standard"),
                    "worker_class": batch.get("worker_class", "default"),
                    "policy_revision": batch.get("policy_revision", ""),
                    "policy_rule_id": batch.get("policy_rule_id", ""),
                    "approval_id": batch.get("approval_id"),
                })
            return item

        workflows_payload = [workflow_payload(batch) for batch in batches]

        trigger_data = {
            "type": "trigger_job",
            "operation_id": self._trigger_operation_id,
            "trigger_type": "runnerlib_eval",
            "workflows": workflows_payload,
            "changed_ci_paths": changed_ci_paths or [],
        }
        if decisions:
            # One decision per workflow file, run or not, with structured
            # reasons. The coordinator stores them on the CI event.
            trigger_data["decisions"] = decisions
        if changed_files is not None:
            trigger_data["changed_files"] = list(changed_files)[:CHANGED_FILES_LIMIT]
            trigger_data["changed_files_total"] = len(changed_files)
        if policy_candidates:
            trigger_data["policy_candidates"] = {
                origin: [workflow_payload(batch, include_authority=False) for batch in candidates]
                for origin, candidates in policy_candidates.items()
            }

        with open(self.triggers_file, 'w') as f:
            json.dump(trigger_data, f, indent=2)

        total_jobs = sum(len(batch["jobs"]) for batch in batches)
        print(
            f"✓ Wrote {len(batches)} workflow(s) / {total_jobs} job trigger(s) "
            f"to {self.triggers_file}",
            file=sys.stderr,
        )

        if self._submit_triggers_via_api(trigger_data):
            try:
                self.triggers_file.unlink()
                print("✓ Triggers submitted via API, removed triggers.json", file=sys.stderr)
            except OSError:
                pass

    def _submit_triggers_via_api(self, trigger_data: dict) -> bool:
        """
        Submit triggers to the coordinator API.

        Return True after an API submission. Return False when API credentials
        are not available. Raise RuntimeError when an authenticated submission
        fails. A remote worker does not process the local triggers.json file.
        """
        if not self._coordinator_url or not self._api_token or not self._job_id:
            # Only warn when running inside the coordinator (job_id is set)
            # but API credentials are missing. For run-local, skip silently.
            if self._job_id:
                missing = []
                if not self._coordinator_url:
                    missing.append("REACTORCIDE_COORDINATOR_URL")
                if not self._api_token:
                    missing.append("REACTORCIDE_API_TOKEN")
                if missing:
                    print(
                        f"⚠ Skipping API trigger submission — missing env vars: {', '.join(missing)}",
                        file=sys.stderr,
                    )
            return False

        url = f"{self._coordinator_url}/api/v1/jobs/{self._job_id}/triggers"
        scheme = urllib.parse.urlparse(url).scheme.lower()
        if scheme not in {"http", "https"}:
            raise RuntimeError("Trigger API URL uses an unsupported transport")
        if scheme != "https" and not self._allow_insecure_transport:
            raise RuntimeError(
                "Trigger API submission requires TLS. Use --allow-insecure-transport "
                "only on an isolated development network."
            )
        body = json.dumps(trigger_data).encode("utf-8")

        req = urllib.request.Request(
            url,
            data=body,
            headers={
                "Content-Type": "application/json",
                "Authorization": f"Bearer {self._api_token}",
            },
            method="POST",
        )

        opener = urllib.request.build_opener(_SecureRedirectHandler(self._allow_insecure_transport))
        return self._send_until_answered(opener, req)

    @staticmethod
    def _send_until_answered(opener: urllib.request.OpenerDirector, req: urllib.request.Request) -> bool:
        """
        Send a submission until the coordinator answers it.

        A lost response (a timeout, a gateway 502/503/504, a dropped
        connection) does not say if the coordinator accepted the submission.
        The body has an operation ID, so the coordinator answers a repeat with
        the workflows that it already created. It answers 409 while the first
        submission still runs. A 500 is an error of the coordinator itself;
        repeat it only a few times.
        """
        deadline = time.monotonic() + SUBMIT_RETRY_SECONDS
        delay = 1.0
        server_errors = 0
        while True:
            try:
                with opener.open(req, timeout=30) as resp:
                    if resp.status == 201:
                        return True
                    raise RuntimeError(f"Trigger API returned status {resp.status}")
            except urllib.error.HTTPError as exc:
                error = RuntimeError(f"Trigger API returned status {exc.code}")
                cause: Exception = exc
                if exc.code == 500:
                    server_errors += 1
                    retry = server_errors < SUBMIT_SERVER_ERROR_ATTEMPTS
                else:
                    retry = exc.code in (408, 409, 425, 429, 502, 503, 504)
            except (urllib.error.URLError, http.client.HTTPException, OSError) as exc:
                error, cause, retry = RuntimeError("Trigger API submission failed"), exc, True
            if not retry or time.monotonic() + delay > deadline:
                raise error from cause
            print(f"⚠ {error}; sending the same submission again in {delay:.0f} s", file=sys.stderr)
            time.sleep(delay)
            delay = min(delay * 2, 15.0)

    def log_next_job(self, job_name: str, reason: str = "") -> None:
        """
        Log what job should run next (for local execution mode).

        Args:
            job_name: Name of the next job to run
            reason: Optional reason/description

        This is useful when running locally to show what would happen next
        in the workflow without actually triggering it.
        """
        msg = f"📋 Next job to run: {job_name}"
        if reason:
            msg += f" (reason: {reason})"
        print(msg, file=sys.stderr)


# Module-level convenience functions for simpler API

# Global context instance
_global_context: Optional[WorkflowContext] = None


def _get_context() -> WorkflowContext:
    """Get or create the global workflow context."""
    global _global_context
    if _global_context is None:
        _global_context = WorkflowContext()
    return _global_context


def trigger_job(
    job_name: str,
    env: Optional[Dict[str, str]] = None,
    depends_on: Optional[List[str]] = None,
    condition: str = "all_success",
    **kwargs
) -> None:
    """
    Trigger a follow-up job.

    Args:
        job_name: Name of the job to trigger
        env: Environment variables to pass to the job
        depends_on: List of job names this job depends on
        condition: Condition for triggering ("all_success", "any_failed", "always")
        **kwargs: Additional job parameters (source_url, source_ref, container_image, etc.)

    Example:
        trigger_job("deploy", env={"TARGET": "staging"}, depends_on=["test"])
    """
    ctx = _get_context()
    ctx.trigger_job(job_name, env, depends_on, condition, **kwargs)


def submit_job(job_name: str, env: Optional[Dict[str, str]] = None, **kwargs) -> None:
    """
    Alias for trigger_job() for backward compatibility.

    Args:
        job_name: Name of the job to submit
        env: Environment variables to pass to the job
        **kwargs: Additional job parameters
    """
    trigger_job(job_name, env, **kwargs)


def flush_triggers() -> None:
    """
    Write accumulated triggers to the triggers file.

    This should be called at the end of your job script to ensure
    all triggered jobs are recorded.
    """
    ctx = _get_context()
    ctx.flush_triggers()


def log_next_job(job_name: str, reason: str = "") -> None:
    """
    Log what job should run next (for local execution mode).

    Args:
        job_name: Name of the next job to run
        reason: Optional reason/description
    """
    ctx = _get_context()
    ctx.log_next_job(job_name, reason)


def set_workflow_var(key: str, value: Any) -> None:
    """Set a workflow variable for future jobs."""
    ctx = _get_context()
    ctx.set_workflow_var(key, value)


def set_workflow_output(key: str, value: Any) -> None:
    """Set a node-scoped workflow output for future jobs."""
    ctx = _get_context()
    ctx.set_workflow_output(key, value)


def workflow_vars() -> Dict[str, Any]:
    """Load current workflow variables from RC_WF_VARS_FILE."""
    ctx = _get_context()
    return ctx.workflow_vars()


# Git utility functions

def changed_files(from_ref: str = "HEAD^", to_ref: str = "HEAD", base_dir: str = "/job/src") -> List[str]:
    """
    Get list of changed files between two git refs.

    Args:
        from_ref: Starting git ref (default: HEAD^)
        to_ref: Ending git ref (default: HEAD)
        base_dir: Base directory of git repository (default: /job/src)

    Returns:
        List of file paths that changed between the refs

    Example:
        # Get files changed in the last commit
        files = changed_files()

        # Get files changed in a PR
        files = changed_files("origin/main", "HEAD")
    """
    try:
        result = subprocess.run(
            ["git", "diff", "--name-only", from_ref, to_ref],
            cwd=base_dir,
            capture_output=True,
            text=True,
            check=True
        )
        files = result.stdout.strip().split("\n")
        return [f for f in files if f]  # Filter empty strings
    except subprocess.CalledProcessError as e:
        print(f"⚠ Error getting changed files: {e}", file=sys.stderr)
        return []


def git_info(base_dir: str = "/job/src") -> Dict[str, Optional[str]]:
    """
    Get git repository information.

    Args:
        base_dir: Base directory of git repository (default: /job/src)

    Returns:
        Dictionary with git information:
        - branch: Current branch name
        - commit: Current commit SHA
        - short_commit: Short commit SHA (7 chars)
        - tag: Current tag (if on a tag)
        - remote_url: Remote origin URL

    Example:
        info = git_info()
        print(f"Building commit {info['commit']} on branch {info['branch']}")
    """
    info: Dict[str, Optional[str]] = {
        "branch": None,
        "commit": None,
        "short_commit": None,
        "tag": None,
        "remote_url": None,
    }

    try:
        # Get current branch
        result = subprocess.run(
            ["git", "rev-parse", "--abbrev-ref", "HEAD"],
            cwd=base_dir,
            capture_output=True,
            text=True,
            check=True
        )
        info["branch"] = result.stdout.strip()
    except subprocess.CalledProcessError:
        pass

    try:
        # Get current commit
        result = subprocess.run(
            ["git", "rev-parse", "HEAD"],
            cwd=base_dir,
            capture_output=True,
            text=True,
            check=True
        )
        commit = result.stdout.strip()
        info["commit"] = commit
        info["short_commit"] = commit[:7] if commit else None
    except subprocess.CalledProcessError:
        pass

    try:
        # Get current tag (if any)
        result = subprocess.run(
            ["git", "describe", "--exact-match", "--tags"],
            cwd=base_dir,
            capture_output=True,
            text=True,
            check=True
        )
        info["tag"] = result.stdout.strip()
    except subprocess.CalledProcessError:
        pass

    try:
        # Get remote URL
        result = subprocess.run(
            ["git", "config", "--get", "remote.origin.url"],
            cwd=base_dir,
            capture_output=True,
            text=True,
            check=True
        )
        info["remote_url"] = result.stdout.strip()
    except subprocess.CalledProcessError:
        pass

    return info


# Context manager for automatic trigger flushing

class workflow_context:
    """
    Context manager that automatically flushes triggers on exit.

    Example:
        with workflow_context() as ctx:
            ctx.trigger_job("deploy", env={"TARGET": "staging"})
            # Triggers are automatically flushed on exit
    """

    def __init__(self, triggers_file: str = "/job/triggers.json"):
        self.ctx = WorkflowContext(triggers_file)

    def __enter__(self) -> WorkflowContext:
        return self.ctx

    def __exit__(self, exc_type, exc_val, exc_tb):
        if exc_type is None:  # Only flush if no exception
            self.ctx.flush_triggers()
        return False  # Don't suppress exceptions
