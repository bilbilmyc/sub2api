"""Only trusted custom code runs in the write job. Never check out release files."""
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile

REPO = "bilbilmyc/sub2api"
OFFICIAL = "Wei-Shaw/sub2api"
BASE = "custom"


def run(*args, env=None):
    return subprocess.check_output(args, text=True, env=env).strip()


def git(*args):
    return run("git", *args)


def note(message):
    print(message)
    if "GITHUB_STEP_SUMMARY" in os.environ:
        with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as out:
            print(message, file=out)


def release_tag(release):
    tag = release["tag_name"]
    if release["draft"] or release["prerelease"] or not release.get("published_at"):
        return None
    return tag if re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag) else None


def ancestor(old, new):
    status = subprocess.run(["git", "merge-base", "--is-ancestor", old, new]).returncode
    if status not in (0, 1):
        raise RuntimeError("Cannot check release ancestry")
    return status == 0


def commit(tree, parents, subject):
    args = ["commit-tree", tree, "-m", subject]
    for parent in parents:
        args.extend(["-p", parent])
    return git(*args)


def candidate(base, upstream, tag):
    # Retain the fork's workflows exactly. Upstream workflow changes require
    # separate review. Use a temporary index, never execute upstream code here.
    changed = git("diff", "--name-only", git("merge-base", base, upstream),
                  upstream, "--", ".github/workflows")
    with tempfile.TemporaryDirectory() as directory:
        env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / "index"))
        run("git", "read-tree", upstream, env=env)
        run("git", "restore", "--staged", "--source=" + base,
            "--", ".github/workflows", env=env)
        tree = run("git", "write-tree", env=env)
    theirs = commit(tree, [upstream], "Keep custom Actions workflows for " + tag)
    merge = subprocess.run(["git", "merge-tree", "--write-tree", base, theirs],
                           capture_output=True, text=True)
    if merge.returncode == 1:
        return theirs, True, bool(changed)
    if merge.returncode != 0:
        raise RuntimeError("Cannot simulate upstream merge")
    merged = commit(merge.stdout.splitlines()[0], [base, theirs], "Merge upstream " + tag)
    return merged, False, bool(changed)


def main():
    if os.environ["GITHUB_REPOSITORY"] != REPO:
        raise RuntimeError("Unexpected repository")
    latest = json.loads(run("gh", "api", "repos/" + OFFICIAL + "/releases/latest"))
    tag = release_tag(latest)
    if not tag:
        return note("No stable semantic release to sync.")
    base = git("rev-parse", "HEAD")
    git("fetch", "--no-tags", "https://github.com/" + OFFICIAL + ".git", "refs/tags/" + tag)
    upstream = git("rev-parse", "FETCH_HEAD^{commit}")
    link = f"https://github.com/{OFFICIAL}/releases/tag/{tag}"
    note(f"Official [{tag}]({link}) at {upstream}, custom at {base}.")
    if ancestor(upstream, base):
        return note("Already included. No branch or PR created.")
    current = git("show", base + ":backend/cmd/server/VERSION")
    if tuple(map(int, tag[1:].split("."))) <= tuple(map(int, current.split("."))):
        return note("Release is not newer. Check tag ancestry manually.")
    branch = "sync/upstream-" + tag
    found = json.loads(run("gh", "pr", "list", "--repo", REPO, "--state", "all",
                           "--base", BASE, "--head", branch, "--json", "url,state"))
    if found:
        return note("Already handled. " + found[0]["url"])
    if os.environ.get("CHECK_ONLY") != "false":
        return note("Check only. No changes made.")
    git("config", "user.name", "github-actions[bot]")
    git("config", "user.email", "41898282+github-actions[bot]@users.noreply.github.com")
    head, conflict, workflow_changes = candidate(base, upstream, tag)
    remote = git("ls-remote", "--heads", "origin", "refs/heads/" + branch)
    if remote:
        # Recover a failed PR creation, but never overwrite a changed branch.
        git("fetch", "--no-tags", "origin", "refs/heads/" + branch)
        existing = git("rev-parse", "FETCH_HEAD")
        if not ancestor(upstream, existing) or git("rev-parse", existing + "^{tree}") != git("rev-parse", head + "^{tree}"):
            raise RuntimeError("Existing sync branch differs. Manual review required.")
        head = existing
    else:
        git("push", "--no-follow-tags", "origin", head + ":refs/heads/" + branch)
    url = os.environ["GITHUB_SERVER_URL"] + "/" + REPO + "/actions/runs/" + os.environ["GITHUB_RUN_ID"]
    body = (f"[官方正式版 {tag}]({link}) · [本次自动检查和测试]({url})\n\n"
            "请核对数据库迁移、计费、视频和分组权限。保留定制工作流，使用 Create a merge commit 合并。"
            "本任务不会批准、合并、构建镜像或部署。")
    if workflow_changes:
        body += "\n\n官方工作流有变更，已保留本仓库的 Actions 配置，请另行审查差异。"
    if conflict:
        body += "\n\n存在合并冲突。请手动解决后运行 CI，暂勿合并。"
    pr = run("gh", "pr", "create", "--repo", REPO, "--base", BASE, "--head", branch,
             "--title", "同步官方正式版 " + tag, "--body", body,
             *(["--draft"] if conflict else []))
    note(pr)
    if conflict:
        raise RuntimeError("Draft PR created. Merge conflicts require review.")
    with open(os.environ["GITHUB_OUTPUT"], "a") as out:
        print("sha=" + head, file=out)


if __name__ == "__main__":
    main()
