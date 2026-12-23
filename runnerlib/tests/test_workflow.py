"""
Tests for workflow orchestration utilities.
"""

import json
import os
import subprocess
import tempfile
from pathlib import Path
from unittest.mock import patch, MagicMock, call
from uuid import UUID

import pytest

from src.workflow import (
    JobTrigger,
    WorkflowContext,
    trigger_job,
    submit_job,
    flush_triggers,
    log_next_job,
    set_workflow_output,
    set_workflow_var,
    changed_files,
    git_info,
    workflow_vars,
    workflow_context,
    _get_context,
)


class TestJobTrigger:
    """Tests for JobTrigger dataclass."""

    def test_basic_trigger(self):
        """Test creating a basic job trigger."""
        trigger = JobTrigger(job_name="test")

        assert trigger.job_name == "test"
        assert trigger.depends_on == []
        assert trigger.condition == "all_success"
        assert trigger.env == {}

    def test_trigger_with_all_fields(self):
        """Test creating a trigger with all fields."""
        trigger = JobTrigger(
            job_name="deploy",
            depends_on=["test", "build"],
            condition="all_success",
            env={"TARGET": "production"},
            source_type="git",
            source_url="https://github.com/user/repo.git",
            source_ref="main",
            ci_source_type="git",
            ci_source_url="https://github.com/user/ci.git",
            ci_source_ref="main",
            container_image="reactorcide/runner:latest",
            job_command="make deploy",
            priority=10,
            timeout=1800,
        )

        assert trigger.job_name == "deploy"
        assert trigger.depends_on == ["test", "build"]
        assert trigger.env == {"TARGET": "production"}
        assert trigger.source_type == "git"
        assert trigger.priority == 10
        assert trigger.timeout == 1800

    def test_trigger_for_each_fields(self):
        """Test trigger metadata for for_each expansion."""
        trigger = JobTrigger(
            job_name="test-one",
            for_each=["py310", "py311"],
            item_var="PYTHON_VERSION",
        )

        result = trigger.to_dict()

        assert result["for_each"] == ["py310", "py311"]
        assert result["item_var"] == "PYTHON_VERSION"

    def test_to_dict_excludes_none(self):
        """Test that to_dict() excludes None values."""
        trigger = JobTrigger(
            job_name="test",
            env={"KEY": "value"},
            source_url="https://github.com/user/repo.git",
        )

        result = trigger.to_dict()

        # Should include non-None values
        assert result["job_name"] == "test"
        assert result["env"] == {"KEY": "value"}
        assert result["source_url"] == "https://github.com/user/repo.git"

        # Should exclude None values
        assert "source_type" not in result
        assert "priority" not in result
        assert "timeout" not in result


class TestWorkflowContext:
    """Tests for WorkflowContext class."""

    def test_initialization(self):
        """Test WorkflowContext initialization."""
        ctx = WorkflowContext(triggers_file="/tmp/test-triggers.json")

        assert ctx.triggers_file == Path("/tmp/test-triggers.json")
        assert ctx.triggers == []

    def test_eval_trigger_matches_go_cross_language_fixture(self, tmp_path):
        triggers_file = tmp_path / "triggers.json"
        ctx = WorkflowContext(triggers_file=str(triggers_file))
        ctx._trigger_operation_id = "cross-language-fixture"
        ctx.flush_workflow_batches(
            [{
                "id": "backend-tests", "name": "Backend Tests",
                "source_file": ".reactorcide/workflows/backend.yaml",
                "ci_origin": "base", "ci_repository": "https://example.invalid/upstream/repo.git",
                "ci_sha": "base-sha", "execution_profile": "standard",
                "worker_class": "default",
                "dependency_paths": [".reactorcide/workflows/backend.yaml"],
                "jobs": [JobTrigger(job_name="test", job_command="true")],
            }],
            changed_ci_paths=[".reactorcide/workflows/backend.yaml", ".reactorcide/jobs/unrelated.yaml"],
            policy_candidates={
                "base": [{
                    "id": "backend-tests", "name": "Backend Tests", "explicit_id": True,
                    "event_matched": True, "source_file": ".reactorcide/workflows/backend.yaml",
                    "dependency_paths": [".reactorcide/workflows/backend.yaml"],
                    "jobs": [JobTrigger(job_name="test", job_command="true")],
                }],
                "head": [{
                    "id": "backend-tests", "name": "Backend Tests", "explicit_id": True,
                    "event_matched": True, "source_file": ".reactorcide/workflows/backend.yaml",
                    "dependency_paths": [".reactorcide/workflows/backend.yaml"],
                    "jobs": [JobTrigger(job_name="test", job_command="true")],
                }],
            },
        )
        expected = Path(__file__).parents[2] / "testdata" / "runnerlib_eval_trigger.json"
        assert json.loads(triggers_file.read_text()) == json.loads(expected.read_text())

    def test_environment_properties(self):
        """Test accessing environment properties."""
        with patch.dict(os.environ, {
            "REACTORCIDE_JOB_ID": "job-123",
            "REACTORCIDE_GIT_BRANCH": "main",
            "REACTORCIDE_GIT_COMMIT": "abc123",
            "REACTORCIDE_GIT_REF": "refs/heads/main",
        }):
            ctx = WorkflowContext()

            assert ctx.job_id == "job-123"
            assert ctx.branch == "main"
            assert ctx.commit == "abc123"
            assert ctx.ref == "refs/heads/main"

    _JOB_ENV_NAMES = (
        "REACTORCIDE_GIT_BRANCH", "REACTORCIDE_GIT_COMMIT", "REACTORCIDE_GIT_REF",
        "REACTORCIDE_BRANCH", "REACTORCIDE_SHA", "REACTORCIDE_EVENT_TYPE",
        "REACTORCIDE_PR_NUMBER", "REACTORCIDE_HEAD_REF", "REACTORCIDE_PR_REF",
    )

    def _job_env(self, values):
        env = {k: v for k, v in os.environ.items() if k not in self._JOB_ENV_NAMES}
        env.update(values)
        return patch.dict(os.environ, env, clear=True)

    def test_environment_properties_from_push_job_env(self):
        with self._job_env({
            "REACTORCIDE_EVENT_TYPE": "push",
            "REACTORCIDE_BRANCH": "main",
            "REACTORCIDE_SHA": "abc123",
        }):
            ctx = WorkflowContext()
            assert ctx.branch == "main"
            assert ctx.commit == "abc123"
            assert ctx.ref == "refs/heads/main"

    def test_environment_properties_from_pull_request_job_env(self):
        # REACTORCIDE_BRANCH is the target branch of a pull request. The
        # branch of the code under test is the head branch.
        with self._job_env({
            "REACTORCIDE_EVENT_TYPE": "pull_request_updated",
            "REACTORCIDE_BRANCH": "main",
            "REACTORCIDE_PR_NUMBER": "42",
            "REACTORCIDE_HEAD_REF": "feature/x",
            "REACTORCIDE_SHA": "def456",
        }):
            ctx = WorkflowContext()
            assert ctx.branch == "feature/x"
            assert ctx.commit == "def456"
            assert ctx.ref == "refs/heads/feature/x"

    def test_environment_properties_from_tag_job_env(self):
        with self._job_env({
            "REACTORCIDE_EVENT_TYPE": "tag_created",
            "REACTORCIDE_BRANCH": "v1.2.3",
            "REACTORCIDE_SHA": "aaa111",
        }):
            ctx = WorkflowContext()
            assert ctx.branch is None
            assert ctx.ref == "refs/tags/v1.2.3"
            assert ctx.commit == "aaa111"

    def test_environment_properties_empty_job_env(self):
        with self._job_env({}):
            ctx = WorkflowContext()
            assert ctx.branch is None
            assert ctx.commit is None
            assert ctx.ref is None

    def test_trigger_job(self):
        """Test triggering a job."""
        ctx = WorkflowContext()

        ctx.trigger_job("deploy", env={"TARGET": "staging"})

        assert len(ctx.triggers) == 1
        assert ctx.triggers[0].job_name == "deploy"
        assert ctx.triggers[0].env == {"TARGET": "staging"}

    def test_trigger_job_with_dependencies(self):
        """Test triggering a job with dependencies."""
        ctx = WorkflowContext()

        ctx.trigger_job(
            "deploy",
            env={"TARGET": "production"},
            depends_on=["test", "build"],
            condition="all_success",
        )

        assert len(ctx.triggers) == 1
        trigger = ctx.triggers[0]
        assert trigger.job_name == "deploy"
        assert trigger.depends_on == ["test", "build"]
        assert trigger.condition == "all_success"

    def test_submit_job_alias(self):
        """Test that submit_job is an alias for trigger_job."""
        ctx = WorkflowContext()

        ctx.submit_job("test", env={"KEY": "value"})

        assert len(ctx.triggers) == 1
        assert ctx.triggers[0].job_name == "test"

    def test_flush_triggers_creates_file(self):
        """Test that flush_triggers creates a JSON file."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"
            ctx = WorkflowContext(triggers_file=str(triggers_file))

            ctx.trigger_job("test")
            ctx.trigger_job("deploy", depends_on=["test"])
            ctx.flush_triggers()

            assert triggers_file.exists()

            with open(triggers_file) as f:
                data = json.load(f)

            assert data["type"] == "trigger_job"
            assert data["trigger_type"] == "runnerlib"
            assert str(UUID(data["operation_id"])) == data["operation_id"]
            assert len(data["jobs"]) == 2
            assert data["jobs"][0]["job_name"] == "test"
            assert data["jobs"][1]["job_name"] == "deploy"

    def test_flush_triggers_appends_to_existing(self):
        """Test that flush_triggers appends to existing file."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            # Create existing file
            existing_data = {
                "type": "trigger_job",
                "jobs": [{"job_name": "existing"}]
            }
            with open(triggers_file, 'w') as f:
                json.dump(existing_data, f)

            # Add new triggers
            ctx = WorkflowContext(triggers_file=str(triggers_file))
            ctx.trigger_job("new")
            ctx.flush_triggers()

            # Verify both exist
            with open(triggers_file) as f:
                data = json.load(f)

            assert len(data["jobs"]) == 2
            assert data["jobs"][0]["job_name"] == "existing"
            assert data["jobs"][1]["job_name"] == "new"

    def test_flush_triggers_empty_does_nothing(self):
        """Test that flush_triggers does nothing when no triggers."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"
            ctx = WorkflowContext(triggers_file=str(triggers_file))

            ctx.flush_triggers()

            assert not triggers_file.exists()

    def test_log_next_job(self):
        """Test log_next_job prints message."""
        ctx = WorkflowContext()

        # Should not raise exception
        ctx.log_next_job("deploy", reason="tests passed")

    def test_workflow_vars_loads_json_file(self):
        """Test loading workflow variables from RC_WF_VARS_FILE."""
        with tempfile.TemporaryDirectory() as tmpdir:
            vars_file = Path(tmpdir) / "workflow-vars.json"
            vars_file.write_text(json.dumps({"targets": ["linux"], "flag": True}))
            with patch.dict(os.environ, {
                "RC_WF_VARS_FILE": str(vars_file),
                "RC_WF_VARS_JSON": "",
            }):
                ctx = WorkflowContext()

                assert ctx.workflow_vars() == {"targets": ["linux"], "flag": True}

    def test_workflow_vars_loads_inline_json(self):
        """The coordinator can supply variables without a shared file."""
        with patch.dict(os.environ, {"RC_WF_VARS_JSON": '{"target":"windows"}'}, clear=False):
            ctx = WorkflowContext()

            assert ctx.workflow_vars() == {"target": "windows"}

    def test_set_workflow_var_and_output(self):
        """Test writing workflow variables and outputs."""
        with tempfile.TemporaryDirectory() as tmpdir:
            output_file = Path(tmpdir) / "workflow-output.json"
            with patch.dict(os.environ, {"RC_WF_OUTPUT_FILE": str(output_file)}):
                ctx = WorkflowContext()

                ctx.set_workflow_var("targets", ["linux", "darwin"])
                ctx.set_workflow_output("artifact", "dist/app.tar.gz")

                with open(output_file) as f:
                    data = json.load(f)

                assert data["vars"]["targets"] == ["linux", "darwin"]
                assert data["outputs"]["artifact"] == "dist/app.tar.gz"


class TestModuleLevelFunctions:
    """Tests for module-level convenience functions."""

    def setUp(self):
        """Reset global context before each test."""
        import src.workflow as workflow_module
        workflow_module._global_context = None

    def test_trigger_job_convenience(self):
        """Test module-level trigger_job function."""
        self.setUp()

        trigger_job("test", env={"KEY": "value"})

        ctx = _get_context()
        assert len(ctx.triggers) == 1
        assert ctx.triggers[0].job_name == "test"

    def test_submit_job_convenience(self):
        """Test module-level submit_job function."""
        self.setUp()

        submit_job("deploy", env={"TARGET": "staging"})

        ctx = _get_context()
        assert len(ctx.triggers) == 1
        assert ctx.triggers[0].job_name == "deploy"

    def test_flush_triggers_convenience(self):
        """Test module-level flush_triggers function."""
        self.setUp()

        with tempfile.TemporaryDirectory() as tmpdir:
            os.environ["TRIGGERS_FILE"] = str(Path(tmpdir) / "triggers.json")

            trigger_job("test")

            # Override the global context's triggers file
            ctx = _get_context()
            ctx.triggers_file = Path(tmpdir) / "triggers.json"

            flush_triggers()

            assert ctx.triggers_file.exists()

    def test_log_next_job_convenience(self):
        """Test module-level log_next_job function."""
        self.setUp()

        # Should not raise exception
        log_next_job("deploy", reason="tests passed")

    def test_workflow_output_convenience(self):
        """Test module-level workflow output functions."""
        self.setUp()

        with tempfile.TemporaryDirectory() as tmpdir:
            output_file = Path(tmpdir) / "workflow-output.json"
            os.environ["RC_WF_OUTPUT_FILE"] = str(output_file)

            set_workflow_var("matrix", ["linux"])
            set_workflow_output("result", "ok")

            with open(output_file) as f:
                data = json.load(f)

            assert data["vars"]["matrix"] == ["linux"]
            assert data["outputs"]["result"] == "ok"

            del os.environ["RC_WF_OUTPUT_FILE"]

    def test_workflow_vars_convenience(self):
        """Test module-level workflow_vars function."""
        self.setUp()

        with tempfile.TemporaryDirectory() as tmpdir:
            vars_file = Path(tmpdir) / "workflow-vars.json"
            vars_file.write_text(json.dumps({"foo": "bar"}))
            with patch.dict(os.environ, {
                "RC_WF_VARS_FILE": str(vars_file),
                "RC_WF_VARS_JSON": "",
            }):
                assert workflow_vars() == {"foo": "bar"}


class TestGitUtilities:
    """Tests for git utility functions."""

    @patch('subprocess.run')
    def test_changed_files(self, mock_run):
        """Test changed_files function."""
        mock_run.return_value = MagicMock(
            stdout="file1.py\nfile2.js\nfile3.md\n",
            returncode=0
        )

        files = changed_files("HEAD^", "HEAD", "/job/src")

        assert files == ["file1.py", "file2.js", "file3.md"]
        mock_run.assert_called_once_with(
            ["git", "diff", "--name-only", "HEAD^", "HEAD"],
            cwd="/job/src",
            capture_output=True,
            text=True,
            check=True
        )

    @patch('subprocess.run')
    def test_changed_files_with_custom_refs(self, mock_run):
        """Test changed_files with custom refs."""
        mock_run.return_value = MagicMock(
            stdout="src/main.py\n",
            returncode=0
        )

        files = changed_files("origin/main", "feature-branch", "/project")

        assert files == ["src/main.py"]
        mock_run.assert_called_once_with(
            ["git", "diff", "--name-only", "origin/main", "feature-branch"],
            cwd="/project",
            capture_output=True,
            text=True,
            check=True
        )

    @patch('subprocess.run')
    def test_changed_files_error(self, mock_run):
        """Test changed_files handles errors gracefully."""
        mock_run.side_effect = subprocess.CalledProcessError(1, "git")

        files = changed_files()

        assert files == []

    @patch('subprocess.run')
    def test_git_info(self, mock_run):
        """Test git_info function."""
        # Mock multiple git commands
        mock_run.side_effect = [
            MagicMock(stdout="main\n", returncode=0),  # branch
            MagicMock(stdout="abc123def456\n", returncode=0),  # commit
            subprocess.CalledProcessError(1, "git"),  # tag (not on a tag)
            MagicMock(stdout="https://github.com/user/repo.git\n", returncode=0),  # remote
        ]

        info = git_info("/job/src")

        assert info["branch"] == "main"
        assert info["commit"] == "abc123def456"
        assert info["short_commit"] == "abc123d"
        assert info["tag"] is None
        assert info["remote_url"] == "https://github.com/user/repo.git"

    @patch('subprocess.run')
    def test_git_info_with_tag(self, mock_run):
        """Test git_info when on a tag."""
        mock_run.side_effect = [
            MagicMock(stdout="main\n", returncode=0),  # branch
            MagicMock(stdout="abc123\n", returncode=0),  # commit
            MagicMock(stdout="v1.0.0\n", returncode=0),  # tag
            MagicMock(stdout="https://github.com/user/repo.git\n", returncode=0),  # remote
        ]

        info = git_info()

        assert info["tag"] == "v1.0.0"

    @patch('subprocess.run')
    def test_git_info_all_errors(self, mock_run):
        """Test git_info when all commands fail."""
        mock_run.side_effect = subprocess.CalledProcessError(1, "git")

        info = git_info()

        assert info["branch"] is None
        assert info["commit"] is None
        assert info["short_commit"] is None
        assert info["tag"] is None
        assert info["remote_url"] is None


class TestWorkflowContextManager:
    """Tests for workflow_context context manager."""

    def test_context_manager_success(self):
        """Test context manager flushes on success."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with workflow_context(str(triggers_file)) as ctx:
                ctx.trigger_job("test")

            # Verify triggers were flushed
            assert triggers_file.exists()

            with open(triggers_file) as f:
                data = json.load(f)

            assert len(data["jobs"]) == 1

    def test_context_manager_exception(self):
        """Test context manager does not flush on exception."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            try:
                with workflow_context(str(triggers_file)) as ctx:
                    ctx.trigger_job("test")
                    raise RuntimeError("Test exception")
            except RuntimeError:
                pass

            # Verify triggers were NOT flushed
            assert not triggers_file.exists()

    def test_context_manager_provides_context(self):
        """Test context manager provides WorkflowContext."""
        with workflow_context() as ctx:
            assert isinstance(ctx, WorkflowContext)
            assert hasattr(ctx, 'trigger_job')
            assert hasattr(ctx, 'flush_triggers')


class TestAPITriggerSubmission:
    def test_rejects_credentials_without_tls(self, tmp_path):
        triggers_file = tmp_path / "triggers.json"
        with patch.dict(os.environ, {
            "REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
            "REACTORCIDE_API_TOKEN": "test-token",
            "REACTORCIDE_JOB_ID": "job-123",
        }):
            ctx = WorkflowContext(triggers_file=str(triggers_file))
            ctx.trigger_job("test")

            with patch("urllib.request.build_opener") as build_opener:
                with pytest.raises(RuntimeError, match="requires TLS"):
                    ctx.flush_triggers()

            build_opener.assert_not_called()
            assert triggers_file.exists()

    """Tests for API-based trigger submission."""

    def test_submit_triggers_via_api_success(self):
        """Test that successful API submission deletes triggers.json."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with patch.dict(os.environ, {
                "REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
                "REACTORCIDE_API_TOKEN": "test-token",
                "REACTORCIDE_JOB_ID": "job-123",
            }):
                ctx = WorkflowContext(triggers_file=str(triggers_file), allow_insecure_transport=True)
                ctx.trigger_job("test", env={"KEY": "value"})

                # Mock the API call to succeed
                mock_response = MagicMock()
                mock_response.status = 201
                mock_response.__enter__ = MagicMock(return_value=mock_response)
                mock_response.__exit__ = MagicMock(return_value=False)

                mock_opener = MagicMock()
                mock_opener.open.return_value = mock_response
                with patch('urllib.request.build_opener', return_value=mock_opener):
                    ctx.flush_triggers()

                    # Verify API was called
                    mock_opener.open.assert_called_once()
                    req = mock_opener.open.call_args[0][0]
                    assert req.full_url == "http://coordinator:6080/api/v1/jobs/job-123/triggers"
                    assert req.get_header("Authorization") == "Bearer test-token"
                    assert req.get_header("Content-type") == "application/json"

                    # Verify body contains trigger data
                    body = json.loads(req.data.decode("utf-8"))
                    assert body["type"] == "trigger_job"
                    assert body["trigger_type"] == "runnerlib"
                    assert str(UUID(body["operation_id"])) == body["operation_id"]
                    assert len(body["jobs"]) == 1
                    assert body["jobs"][0]["job_name"] == "test"

                # triggers.json should be deleted on API success
                assert not triggers_file.exists()

    def test_submit_triggers_via_api_failure_leaves_file(self):
        """Test that an authenticated API failure fails and keeps the file."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with patch.dict(os.environ, {
                "REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
                "REACTORCIDE_API_TOKEN": "test-token",
                "REACTORCIDE_JOB_ID": "job-123",
            }):
                ctx = WorkflowContext(triggers_file=str(triggers_file), allow_insecure_transport=True)
                ctx.trigger_job("test")

                import urllib.error
                mock_opener = MagicMock()
                mock_opener.open.side_effect = urllib.error.URLError("connection refused")
                with patch('urllib.request.build_opener', return_value=mock_opener), \
                        patch('src.workflow.SUBMIT_RETRY_SECONDS', 0):
                    with pytest.raises(RuntimeError, match="submission failed"):
                        ctx.flush_triggers()

                # Keep the file for diagnosis. The remote worker does not use it.
                assert triggers_file.exists()

                with open(triggers_file) as f:
                    data = json.load(f)
                assert data["type"] == "trigger_job"
                assert len(data["jobs"]) == 1

    def test_no_api_credentials_skips_api_submission(self):
        """Test that missing credentials skip API call and keep file."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            # No REACTORCIDE_COORDINATOR_URL or REACTORCIDE_API_TOKEN set
            with patch.dict(os.environ, {}, clear=False):
                # Remove any existing env vars
                env = os.environ.copy()
                env.pop("REACTORCIDE_COORDINATOR_URL", None)
                env.pop("REACTORCIDE_API_TOKEN", None)
                env.pop("REACTORCIDE_JOB_ID", None)

                with patch.dict(os.environ, env, clear=True):
                    ctx = WorkflowContext(triggers_file=str(triggers_file))
                    ctx.trigger_job("test")

                    with patch('urllib.request.urlopen') as mock_urlopen:
                        ctx.flush_triggers()

                        # API should NOT be called
                        mock_urlopen.assert_not_called()

                    # File should exist
                    assert triggers_file.exists()

    def test_api_http_error_leaves_file(self):
        """Test that an HTTP error fails and keeps triggers.json."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with patch.dict(os.environ, {
                "REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
                "REACTORCIDE_API_TOKEN": "test-token",
                "REACTORCIDE_JOB_ID": "job-123",
            }):
                ctx = WorkflowContext(triggers_file=str(triggers_file), allow_insecure_transport=True)
                ctx.trigger_job("test")

                import urllib.error
                mock_opener = MagicMock()
                mock_opener.open.side_effect = urllib.error.HTTPError(
                    url="http://coordinator:6080/api/v1/jobs/job-123/triggers",
                    code=500,
                    msg="Internal Server Error",
                    hdrs={},
                    fp=None,
                )
                with patch('urllib.request.build_opener', return_value=mock_opener), \
                        patch('src.workflow.time.sleep'):
                    with pytest.raises(RuntimeError, match="status 500"):
                        ctx.flush_triggers()
                assert mock_opener.open.call_count == 3, "a coordinator error is repeated a few times only"

                # triggers.json should still exist
                assert triggers_file.exists()

    def test_missing_job_id_skips_api(self):
        """Test that missing job ID skips API submission."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with patch.dict(os.environ, {
                "REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
                "REACTORCIDE_API_TOKEN": "test-token",
                # No REACTORCIDE_JOB_ID
            }, clear=False):
                env = os.environ.copy()
                env.pop("REACTORCIDE_JOB_ID", None)

                with patch.dict(os.environ, env, clear=True):
                    ctx = WorkflowContext(triggers_file=str(triggers_file))
                    ctx.trigger_job("test")

                    with patch('urllib.request.urlopen') as mock_urlopen:
                        ctx.flush_triggers()
                        mock_urlopen.assert_not_called()

                    assert triggers_file.exists()


class TestIntegrationPatterns:
    """Integration tests for common workflow patterns."""

    def test_simple_pipeline_pattern(self):
        """Test simple test-then-deploy pattern."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with patch.dict(os.environ, {"REACTORCIDE_GIT_BRANCH": "main"}):
                with workflow_context(str(triggers_file)) as ctx:
                    # Simulate test passing
                    test_passed = True

                    if test_passed and ctx.branch == "main":
                        ctx.trigger_job("deploy", env={"TARGET": "production"})

            # Verify deploy was triggered
            with open(triggers_file) as f:
                data = json.load(f)

            assert len(data["jobs"]) == 1
            assert data["jobs"][0]["job_name"] == "deploy"
            assert data["jobs"][0]["env"]["TARGET"] == "production"

    def test_parallel_pipeline_pattern(self):
        """Test parallel jobs with dependencies."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            with workflow_context(str(triggers_file)) as ctx:
                # Trigger parallel jobs
                ctx.trigger_job("test", env={"SUITE": "unit"})
                ctx.trigger_job("lint", env={"TOOL": "ruff"})

                # Trigger job that depends on both
                ctx.trigger_job(
                    "build",
                    depends_on=["test", "lint"],
                    condition="all_success"
                )

            # Verify all three were triggered
            with open(triggers_file) as f:
                data = json.load(f)

            assert len(data["jobs"]) == 3

            job_names = [job["job_name"] for job in data["jobs"]]
            assert "test" in job_names
            assert "lint" in job_names
            assert "build" in job_names

            # Verify build depends on test and lint
            build_job = next(j for j in data["jobs"] if j["job_name"] == "build")
            assert set(build_job["depends_on"]) == {"test", "lint"}
            assert build_job["condition"] == "all_success"

    def test_conditional_deploy_pattern(self):
        """Test conditional deploy based on branch."""
        with tempfile.TemporaryDirectory() as tmpdir:
            triggers_file = Path(tmpdir) / "triggers.json"

            # Test on feature branch - should not deploy
            with patch.dict(os.environ, {"REACTORCIDE_GIT_BRANCH": "feature/test"}):
                with workflow_context(str(triggers_file)) as ctx:
                    ctx.trigger_job("test")

                    if ctx.branch == "main":
                        ctx.trigger_job("deploy")

            with open(triggers_file) as f:
                data = json.load(f)

            # Only test should be triggered
            assert len(data["jobs"]) == 1
            assert data["jobs"][0]["job_name"] == "test"

            # Clear file
            triggers_file.unlink()

            # Test on main branch - should deploy
            with patch.dict(os.environ, {"REACTORCIDE_GIT_BRANCH": "main"}):
                with workflow_context(str(triggers_file)) as ctx:
                    ctx.trigger_job("test")

                    if ctx.branch == "main":
                        ctx.trigger_job("deploy")

            with open(triggers_file) as f:
                data = json.load(f)

            # Both should be triggered
            assert len(data["jobs"]) == 2
            job_names = [job["job_name"] for job in data["jobs"]]
            assert "test" in job_names
            assert "deploy" in job_names


def test_trigger_redirect_handler_refuses_other_host():
    """The trigger request carries the job token; a redirect to another
    origin must not be followed."""
    import urllib.error
    import urllib.request

    import pytest

    from src.workflow import _SecureRedirectHandler

    handler = _SecureRedirectHandler(allow_insecure_transport=True)
    req = urllib.request.Request("http://coordinator:6080/api/v1/jobs/j/triggers", data=b"{}", method="POST",
                                 headers={"Authorization": "Bearer x"})
    with pytest.raises(urllib.error.URLError):
        handler.redirect_request(req, None, 302, "Found", {}, "http://evil.example/steal")
    with pytest.raises(urllib.error.URLError):
        handler.redirect_request(req, None, 302, "Found", {}, "http://coordinator:6081/api/v1/jobs/j/triggers")


def _http_error(code):
    import urllib.error
    return urllib.error.HTTPError(url="http://c", code=code, msg="", hdrs={}, fp=None)


def _submit(monkeypatch, tmp_path, answers):
    """Flush one trigger with the scripted answers; return the sent requests."""
    for name, value in {"REACTORCIDE_COORDINATOR_URL": "http://coordinator:6080",
                        "REACTORCIDE_API_TOKEN": "t", "REACTORCIDE_JOB_ID": "job-1"}.items():
        monkeypatch.setenv(name, value)
    created = MagicMock(status=201)
    created.__enter__ = MagicMock(return_value=created)
    created.__exit__ = MagicMock(return_value=False)
    opener = MagicMock()
    opener.open.side_effect = [created if answer == 201 else answer for answer in answers]
    monkeypatch.setattr("urllib.request.build_opener", lambda *_: opener)
    monkeypatch.setattr("src.workflow.time.sleep", lambda _: None)
    ctx = WorkflowContext(triggers_file=str(tmp_path / "triggers.json"), allow_insecure_transport=True)
    ctx.trigger_job("test")
    try:
        ctx.flush_triggers()
    finally:
        sent = [call.args[0].data for call in opener.open.call_args_list]
        assert len(set(sent)) == 1, "a repeat is the same submission with the same operation ID"
    return sent


def test_lost_response_sends_the_same_submission_again(monkeypatch, tmp_path):
    """A 504, a timeout, and "still running" do not fail the evaluation."""
    import http.client
    answers = [_http_error(504), TimeoutError(), http.client.RemoteDisconnected(), _http_error(409), 201]
    assert len(_submit(monkeypatch, tmp_path, answers)) == 5
    assert not (tmp_path / "triggers.json").exists()


@pytest.mark.parametrize("code", [400, 401, 403, 404])
def test_refused_submission_is_not_repeated(monkeypatch, tmp_path, code):
    with pytest.raises(RuntimeError, match=f"status {code}"):
        _submit(monkeypatch, tmp_path, [_http_error(code)])
