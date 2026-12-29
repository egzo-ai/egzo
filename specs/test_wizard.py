# SPDX-License-Identifier: AGPL-3.0-only
# Copyright (C) Neopeak Internet Solutions inc.

"""`egzo project wizard`: a few questions, then egzo.yaml and .env."""

import io
import stat
import subprocess
import urllib.parse

import pexpect
import pytest
import yaml

HARNESSES = ["claude-code", "codex", "opencode", "pi"]
API_KEY = "sk-ant-fake-wizard-key-0123456789"
GH_TOKEN = "ghp_fakewizardtoken0123456789"
DEFAULT_REPO = "https://github.com/acme/app.git"
REGISTRY_HOSTS = [
    "registry.npmjs.org",
    "pypi.org",
    "files.pythonhosted.org",
    "proxy.golang.org",
    "sum.golang.org",
    "index.crates.io",
    "static.crates.io",
    "rubygems.org",
    "index.rubygems.org",
]


def git(project, *args):
    subprocess.run(["git", *args], cwd=project.root, check=True, capture_output=True)


def origin_value(project):
    result = subprocess.run(["git", "config", "--get", "remote.origin.url"], cwd=project.root, capture_output=True, text=True)
    return result.stdout.strip()


def origin_host(project):
    origin = origin_value(project)
    if origin.startswith("git@"):
        return origin[len("git@"):].split(":", 1)[0]
    return urllib.parse.urlparse(origin).hostname or ""


def is_github(project, typed):
    if typed:
        return urllib.parse.urlparse(typed).hostname == "github.com"
    return origin_value(project) == "" or origin_host(project) == "github.com"


class Wizard:
    """Drives `egzo project wizard` on a terminal and keeps everything it printed."""

    def __init__(self, project, timeout=30, env=None):
        self.child = project.pty("project wizard", dimensions=(24, 180), timeout=timeout, env=env)
        self.log = io.BytesIO()
        self.child.logfile_read = self.log

    @property
    def output(self):
        return self.log.getvalue().decode(errors="replace")

    def expect(self, text):
        self.child.expect_exact(text.encode())

    def choose(self, label, index=0):
        self.expect(label)
        if index:
            self.child.send(b"\x1b[C" * index)
        self.child.send(b"\r")

    def type(self, label, value=""):
        self.expect(label)
        self.child.send((value + "\r").encode())

    def registries(self, indexes=()):
        self.expect("Package registries?")
        current = 0
        for target in sorted(indexes):
            if target > current:
                self.child.send(b"\x1b[C" * (target - current))
                current = target
            self.child.send(b" ")
        self.child.send(b"\r")

    def finish(self):
        self.expect("Created egzo.yaml.")
        self.child.expect(pexpect.EOF)
        self.child.close()
        return self.output

    def interrupt(self):
        self.child.expect(pexpect.EOF)
        self.child.close()


def drive(project, *, harness="claude-code", key=API_KEY, repo=None, token="", hub="none", full=False, registries=(), github=None):
    wizard = Wizard(project)
    wizard.choose("Agent?", HARNESSES.index(harness))
    if harness in ("opencode", "pi"):
        wizard.type("Anthropic API key?", key)
    if repo is None:
        repo = "" if origin_value(project) else DEFAULT_REPO
    wizard.type("Git repository?", repo)
    if github is None:
        github = is_github(project, repo)
    if github:
        wizard.type("GitHub token?", token)
    wizard.type("Hub address?", hub)
    wizard.choose("Internet access?", 1 if full else 0)
    if not full:
        wizard.registries(registries)
    return wizard


def run_wizard(project, **kwargs):
    wizard = drive(project, **kwargs)
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    return output


@pytest.mark.parametrize("harness", HARNESSES)
def test_each_agent_choice_gives_a_file_egzo_accepts(project, harness):
    output = run_wizard(project, harness=harness)
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert [a["harness"] for a in document["agents"].values()] == [harness]
    agent = next(iter(document["agents"].values()))
    [(name, provider)] = document["providers"].items()
    assert agent["provider"] == name
    assert document["workspaces"]["scratchpad"] == {}
    assert agent["workspaces"] == ["repo", "scratchpad"]
    assert agent["workdir"] == "repo"
    assert project.sh("project check").returncode == 0, project.sh("project check").stdout
    if harness == "claude-code":
        assert (name, provider) == ("claude", {"type": "anthropic", "credential": {"method": "oauth"}})
        assert "ANTHROPIC_API_KEY" not in (project.root / "egzo.yaml").read_text()
        assert "/login" in output
        assert "Anthropic API key?" not in output
    if harness == "codex":
        assert (name, provider) == ("chatgpt", {"type": "openai", "credential": {"method": "oauth"}})
        assert "Sign in with Device Code" in output
        assert "Anthropic API key?" not in output
    if harness == "opencode":
        assert (name, provider) == ("anthropic", {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"})
        assert document["egress"]["default"]["allow"][0] == "models.opencode.ai"
        assert "Anthropic API key?" in output and "[hidden]" in output
        assert "(OpenCode and pi only; hidden)" not in output
        assert API_KEY in (project.root / ".env").read_text()
        assert API_KEY not in (project.root / "egzo.yaml").read_text()
        assert API_KEY not in output
    if harness == "pi":
        assert (name, provider) == ("anthropic", {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"})
        assert "platform.claude.com" not in (project.root / "egzo.yaml").read_text()
        assert "Anthropic API key?" in output and "[hidden]" in output
        assert "(OpenCode and pi only; hidden)" not in output
        assert API_KEY in (project.root / ".env").read_text()
        assert API_KEY not in (project.root / "egzo.yaml").read_text()
        assert API_KEY not in output
    assert "egzo project up" in output and f"egzo agent spawn {harness.replace('-code', '')} --attach" in output
    assert "left/right to choose, enter to continue" in output
    assert "space to tick, enter to continue" in output


@pytest.mark.parametrize("harness", HARNESSES)
def test_full_access_keeps_the_provider_and_github_and_check_accepts(project, harness):
    output = run_wizard(project, harness=harness, full=True, token=GH_TOKEN)
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    profile = document["egress"]["default"]
    assert profile["allow"] == ["*"]
    assert list(profile["services"]) == ["github"] and len(document["providers"]) == 1
    assert "Package registries?" not in output
    assert project.sh("project check").returncode == 0, project.sh("project check").stdout
    assert GH_TOKEN in (project.root / ".env").read_text()
    assert GH_TOKEN not in (project.root / "egzo.yaml").read_text()


def test_wizard_never_overwrites_an_existing_file(project):
    project.write("name: mine\n")
    result = project.sh("project wizard")
    assert result.returncode != 0
    assert (project.root / "egzo.yaml").read_text() == "name: mine\n"


def test_wizard_without_a_terminal_says_so(project):
    result = project.sh("project wizard")
    assert result.returncode != 0
    assert "terminal" in result.stderr
    assert not (project.root / "egzo.yaml").exists()


def test_wizard_mounts_nothing_from_the_directory(project):
    run_wizard(project)
    resolved = project.sh("project check --resolved").yaml()
    for agent in resolved["agents"].values():
        assert all("host_path" not in mount for mount in agent["workspaces"])


def test_wizard_in_a_git_repository_has_git_ignore_dotenv_and_keeps_the_rest_of_gitignore(project):
    git(project, "init", "-q")
    (project.root / ".gitignore").write_text("node_modules/")
    output = run_wizard(project)
    assert (project.root / ".gitignore").read_text() == "node_modules/\n.env\n"
    assert ".gitignore" in output


@pytest.mark.parametrize("ignore", [".env\n", "*.env\n/.env\n", ".*\n"])
def test_wizard_leaves_gitignore_alone_when_git_already_ignores_dotenv(project, ignore):
    git(project, "init", "-q")
    (project.root / ".gitignore").write_text(ignore)
    run_wizard(project)
    assert (project.root / ".gitignore").read_text() == ignore


def test_wizard_outside_a_git_repository_leaves_gitignore_alone(project):
    run_wizard(project)
    assert not (project.root / ".gitignore").exists()


def test_wizard_points_the_workspace_at_the_origin_over_https(project):
    git(project, "init", "-q")
    git(project, "remote", "add", "origin", "git@github.com:acme/shop.git")
    run_wizard(project)
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["workspaces"]["repo"]["git"]["url"] == "https://github.com/acme/shop.git"


def test_wizard_asks_again_for_a_bad_repository_url_and_converts_ssh(project):
    wizard = Wizard(project)
    wizard.choose("Agent?", 0)
    wizard.expect("Git repository?")
    wizard.child.send(b"acme/shop\r")
    wizard.expect("must be an https URL")
    wizard.expect("Git repository?")
    wizard.child.send(b"git@github.com:acme/shop.git\r")
    wizard.expect("GitHub token?")
    wizard.child.send(b"\r")
    wizard.type("Hub address?", "none")
    wizard.choose("Internet access?", 0)
    wizard.registries()
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    assert "(github.com only; hidden)" not in output
    assert "[hidden, enter to skip]" in output
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["workspaces"]["repo"]["git"]["url"] == "https://github.com/acme/shop.git"


def test_wizard_never_copies_credentials_from_the_origin_url(project):
    git(project, "init", "-q")
    git(project, "remote", "add", "origin", "https://alice:ghp_abcdefghijklmnopqrstuvwxyz0123456789@github.com/acme/shop.git")
    run_wizard(project)
    text = (project.root / "egzo.yaml").read_text()
    assert "ghp_" not in text and "alice" not in text
    assert "github.com/acme/shop.git" in text


def test_wizard_makes_the_secret_key_and_keeps_it_in_dotenv(project):
    output = run_wizard(project)
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    vault, _, name = document["secret_key"].partition("/")
    assert vault == "env" and "vaults" not in document, "the env backend is the built-in vault: nothing to declare"
    dotenv = project.root / ".env"
    lines = [line for line in dotenv.read_text().splitlines() if line and not line.startswith("#")]
    assert len(lines) == 1 and lines[0].startswith(f"{name}=")
    value = lines[0].partition("=")[2]
    assert len(value) >= 32
    assert value not in output
    assert stat.S_IMODE(dotenv.stat().st_mode) == 0o600
    assert ".env" in output
    assert project.sh("project check").returncode == 0


def test_wizard_adds_the_secret_key_to_an_existing_dotenv_and_keeps_its_lines(project):
    (project.root / ".env").write_text("DATABASE_URL=postgres://localhost/shop")
    run_wizard(project)
    text = (project.root / ".env").read_text()
    assert text.startswith("DATABASE_URL=postgres://localhost/shop\n")
    assert "EGZO_PROJECT_SECRET_KEY=" in text
    assert stat.S_IMODE((project.root / ".env").stat().st_mode) == 0o600


def test_wizard_never_replaces_a_secret_key_already_in_dotenv(project):
    existing = "EGZO_PROJECT_SECRET_KEY=" + "a" * 64 + "\n"
    (project.root / ".env").write_text(existing)
    run_wizard(project)
    assert (project.root / ".env").read_text() == existing


def test_wizard_writes_hidden_secrets_only_to_dotenv(project):
    output = run_wizard(project, harness="opencode", token=GH_TOKEN)
    text = (project.root / "egzo.yaml").read_text()
    dotenv = (project.root / ".env").read_text()
    assert "env/ANTHROPIC_API_KEY" in text and "github: env/GITHUB_TOKEN" in text
    assert API_KEY in dotenv and GH_TOKEN in dotenv
    assert API_KEY not in text and GH_TOKEN not in text
    assert API_KEY not in output and GH_TOKEN not in output
    assert stat.S_IMODE((project.root / ".env").stat().st_mode) == 0o600


def test_wizard_with_a_tracked_dotenv_names_variables_and_does_not_offer_to_start(project):
    git(project, "init", "-q")
    (project.root / ".env").write_text("PUBLIC=1\n")
    git(project, "add", ".env")
    wizard = drive(project, harness="opencode", token=GH_TOKEN)
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    assert (project.root / ".env").read_text() == "PUBLIC=1\n"
    assert "openssl rand -hex 32" in output
    assert "EGZO_PROJECT_SECRET_KEY" in output and "ANTHROPIC_API_KEY" in output and "GITHUB_TOKEN" in output
    assert API_KEY not in output and GH_TOKEN not in output
    assert "egzo project up" in output and "egzo agent spawn opencode --attach" in output


def test_wizard_asks_for_a_github_token_only_for_github_repositories(project):
    wizard = drive(project, repo="https://gitlab.com/acme/app.git", github=False)
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    assert "GitHub token?" not in output
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["egress"]["default"]["allow"] == ["gitlab.com"]
    assert "services" not in document["egress"]["default"]
    assert project.sh("project check").returncode == 0


def test_wizard_allows_a_github_repository_without_a_token(project):
    run_wizard(project, token="")
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["egress"]["default"]["allow"] == ["github.com"]
    assert "services" not in document["egress"]["default"]
    check = project.sh("project check")
    assert check.returncode == 0 and "cannot reach github.com" not in check.stdout


def test_wizard_allows_the_package_registry_hosts_chosen(project):
    run_wizard(project, registries=(0, 1, 2, 3, 4))
    allow = yaml.safe_load((project.root / "egzo.yaml").read_text())["egress"]["default"]["allow"]
    assert set(REGISTRY_HOSTS) <= set(allow)
    assert project.sh("project check").returncode == 0


def test_wizard_does_not_guess_package_registries_from_the_directory(project):
    (project.root / "package.json").write_text("{}\n")
    run_wizard(project)
    allow = yaml.safe_load((project.root / "egzo.yaml").read_text())["egress"]["default"]["allow"]
    assert not (set(REGISTRY_HOSTS) & set(allow))


def test_ctrl_c_during_the_questions_leaves_no_files(project):
    wizard = Wizard(project)
    wizard.expect("Agent?")
    wizard.child.send(b"\x03")
    wizard.interrupt()
    assert wizard.child.exitstatus != 0
    assert not (project.root / "egzo.yaml").exists()
    assert not (project.root / ".env").exists()
    assert not (project.root / ".gitignore").exists()


def test_ctrl_c_at_a_text_question_leaves_no_files(project):
    wizard = Wizard(project)
    wizard.choose("Agent?", 0)
    wizard.expect("Git repository?")
    wizard.child.sendcontrol("c")
    wizard.interrupt()
    assert wizard.child.exitstatus != 0
    assert not (project.root / "egzo.yaml").exists()
    assert not (project.root / ".env").exists()
    assert not (project.root / ".gitignore").exists()

def test_wizard_uses_keys_from_the_environment_without_asking(project):
    wizard = Wizard(project, env={"ANTHROPIC_API_KEY": API_KEY, "GITHUB_TOKEN": GH_TOKEN})
    wizard.choose("Agent?", HARNESSES.index("opencode"))
    wizard.expect("using ANTHROPIC_API_KEY from your environment")
    wizard.type("Git repository?", DEFAULT_REPO)
    wizard.expect("using GITHUB_TOKEN from your environment")
    wizard.type("Hub address?", "none")
    wizard.choose("Internet access?", 0)
    wizard.registries()
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    assert "Anthropic API key?" not in output and "GitHub token?" not in output
    assert "using ANTHROPIC_API_KEY from your environment" in output
    assert "using GITHUB_TOKEN from your environment" in output
    assert API_KEY not in output and GH_TOKEN not in output
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["egress"]["default"]["services"] == {"github": "env/GITHUB_TOKEN"}
    assert document["providers"] == {"anthropic": {"type": "anthropic", "credential": "env/ANTHROPIC_API_KEY"}}
    dotenv = (project.root / ".env").read_text()
    assert API_KEY not in dotenv and GH_TOKEN not in dotenv
    assert "EGZO_PROJECT_SECRET_KEY=" in dotenv
    assert "Secrets are in .env." in output
    check = project.sh("project check", env={"ANTHROPIC_API_KEY": API_KEY, "GITHUB_TOKEN": GH_TOKEN})
    assert check.returncode == 0, check.stdout


def test_wizard_stops_when_the_secret_key_is_set_but_empty(project):
    wizard = Wizard(project, env={"EGZO_PROJECT_SECRET_KEY": ""})
    wizard.expect("EGZO_PROJECT_SECRET_KEY is set but empty in the environment")
    wizard.child.expect(pexpect.EOF)
    wizard.child.close()
    assert wizard.child.exitstatus != 0
    assert "Agent?" not in wizard.output
    assert not (project.root / "egzo.yaml").exists()
    assert not (project.root / ".env").exists()
    assert not (project.root / ".gitignore").exists()


def test_wizard_stops_when_the_anthropic_key_is_set_but_empty(project):
    wizard = Wizard(project, env={"ANTHROPIC_API_KEY": ""})
    wizard.choose("Agent?", HARNESSES.index("opencode"))
    wizard.expect("ANTHROPIC_API_KEY is set but empty in the environment")
    wizard.child.expect(pexpect.EOF)
    wizard.child.close()
    assert wizard.child.exitstatus != 0
    assert "Anthropic API key?" not in wizard.output
    assert not (project.root / "egzo.yaml").exists()
    assert not (project.root / ".env").exists()


def test_wizard_stops_when_the_github_token_is_set_but_empty(project):
    wizard = Wizard(project, env={"GITHUB_TOKEN": ""})
    wizard.choose("Agent?", 0)
    wizard.type("Git repository?", DEFAULT_REPO)
    wizard.expect("GITHUB_TOKEN is set but empty in the environment")
    wizard.child.expect(pexpect.EOF)
    wizard.child.close()
    assert wizard.child.exitstatus != 0
    assert "GitHub token?" not in wizard.output
    assert not (project.root / "egzo.yaml").exists()
    assert not (project.root / ".env").exists()


def test_wizard_refuses_egzo_yaml_created_while_asking(project):
    wizard = Wizard(project)
    wizard.choose("Agent?", 0)
    wizard.expect("Git repository?")
    (project.root / "egzo.yaml").write_text("name: someone-else\n")
    wizard.child.send((DEFAULT_REPO + "\r").encode())
    wizard.type("GitHub token?", "")
    wizard.type("Hub address?", "none")
    wizard.choose("Internet access?", 0)
    wizard.registries()
    wizard.expect("egzo.yaml already exists; the wizard never overwrites it")
    wizard.child.expect(pexpect.EOF)
    wizard.child.close()
    assert wizard.child.exitstatus != 0
    assert (project.root / "egzo.yaml").read_text() == "name: someone-else\n"
    assert not (project.root / ".env").exists()

def test_wizard_enter_only_in_empty_folder_passes_project_check(project):
    wizard = Wizard(project)
    for label in ("Agent?", "Git repository?", "Hub address?", "Internet access?", "Package registries?"):
        wizard.expect(label)
        wizard.child.send(b"\r")
    output = wizard.finish()
    assert wizard.child.exitstatus == 0, output
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["hub"] == "http://localhost:8080"
    assert list(document["workspaces"]) == ["scratchpad"]
    agent = next(iter(document["agents"].values()))
    assert agent["workspaces"] == ["scratchpad"]
    assert "workdir" not in agent
    assert "services" not in document["egress"]["default"]
    assert "egzo project register" in output and "in the hub" in output
    assert project.sh("project check").returncode == 0


def test_wizard_without_a_repository_skips_github_and_writes_scratchpad(project):
    output = run_wizard(project, repo="none", hub="none")
    assert "GitHub token?" not in output
    assert "egzo project register" not in output and "in the hub" not in output
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert "hub" not in document
    assert list(document["workspaces"]) == ["scratchpad"]
    assert "services" not in document["egress"]["default"]
    assert project.sh("project check").returncode == 0


def test_wizard_writes_the_hub_and_prints_register(project):
    output = run_wizard(project, hub="")
    document = yaml.safe_load((project.root / "egzo.yaml").read_text())
    assert document["hub"] == "http://localhost:8080"
    assert "egzo project register" in output and "in the hub" in output


def test_wizard_agent_with_a_repository_starts_in_it(project):
    run_wizard(project)
    resolved = project.sh("project check --resolved").yaml()
    agent = next(iter(resolved["agents"].values()))
    assert agent["workdir"] == "/home/agent/workspace/repo"
