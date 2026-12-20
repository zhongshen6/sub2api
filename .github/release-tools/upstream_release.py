"""Follow official release tags while preserving the custom implementation revision."""

import argparse
from pathlib import Path
import re
import subprocess


VERSION_FILE = Path("backend/cmd/server/VERSION")
BASE = r"(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)"


def plan(current, upstream_tag):
    custom = re.fullmatch(BASE + r"(-custom\.(0|[1-9][0-9]*))", current)
    upstream = re.fullmatch("v?" + BASE, upstream_tag)
    if not custom or not upstream:
        raise ValueError("Expected a custom.N version and an official stable release tag")
    current_base = tuple(map(int, custom.group(1, 2, 3)))
    upstream_base = tuple(map(int, upstream.group(1, 2, 3)))
    # Only the official three-part version advances; keep the suffix verbatim.
    version = ".".join(map(str, upstream_base)) + custom.group(4)
    return {
        "changed": str(upstream_base > current_base).lower(),
        "eligible": str(upstream_base >= current_base).lower(),
        "upstream_tag": upstream_tag,
        "version": version,
        "tag": "v" + version,
    }


def git(*args, check=True):
    return subprocess.run(
        ["git", *args], check=check, capture_output=True, text=True,
        encoding="utf-8",
    )


def merge_release(upstream_ref, version):
    if git("status", "--porcelain", "--untracked-files=no").stdout.strip():
        raise ValueError("Refusing to merge into a dirty checkout")
    official = git("show", f"{upstream_ref}:{VERSION_FILE.as_posix()}").stdout.strip()
    expected = plan(VERSION_FILE.read_text(encoding="utf-8").strip(), official)
    if expected["changed"] != "true" or expected["version"] != version:
        raise ValueError("Release tag VERSION does not match the planned upgrade")

    try:
        result = git("merge", "--no-ff", "--no-commit", upstream_ref, check=False)
        conflicts = git("diff", "--name-only", "--diff-filter=U").stdout.splitlines()
        # VERSION is intentionally different in every custom release. All source
        # conflicts must stop synchronization rather than silently discard work.
        if result.returncode and conflicts != [VERSION_FILE.as_posix()]:
            raise RuntimeError(result.stdout + result.stderr)
        VERSION_FILE.write_bytes((version + "\n").encode("ascii"))
        git("add", VERSION_FILE.as_posix())
        git("commit", "-m", f"chore: follow upstream release {version}")
    except Exception:
        # Only abort the merge started above, never reset unrelated local changes.
        if git("rev-parse", "--verify", "MERGE_HEAD", check=False).returncode == 0:
            git("merge", "--abort")
        raise


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    planning = commands.add_parser("plan")
    planning.add_argument("--upstream-tag", required=True)
    planning.add_argument("--github-output", type=Path, required=True)
    merging = commands.add_parser("merge")
    merging.add_argument("--upstream-ref", required=True)
    merging.add_argument("--version", required=True)
    args = parser.parse_args()
    if args.command == "merge":
        merge_release(args.upstream_ref, args.version)
    else:
        values = plan(VERSION_FILE.read_text(encoding="utf-8").strip(), args.upstream_tag)
        with args.github_output.open("a", encoding="utf-8") as output:
            output.writelines(f"{key}={value}\n" for key, value in values.items())
        print(values)


if __name__ == "__main__":
    main()
