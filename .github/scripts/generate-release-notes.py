#!/usr/bin/env python3
"""
Generate deep patch notes for Plural releases.

For each PR merged between two tags, fetches the git diff and sends it to an
LLM to produce an accurate, user-facing summary.  Falls back to the PR body
description when OPENAI_API_KEY is not set.

Categories match .github/release.yml.
"""

import argparse
import json
import os
import re
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor, as_completed

CATEGORIES = [
    ("Breaking Changes ⚠️", {"breaking-change"}),
    ("New Features 🎉", {"enhancement"}),
    ("Bug Fixes 🐛", {"bug-fix"}),
    ("Dependency Updates", {"dependencies"}),
]

EXCLUDED_LABELS = {"ignore-for-release"}

REPO = os.environ.get("GITHUB_REPOSITORY", "pluralsh/plural")

# Commit pluralsh/console released as v0.12.65, its last release before the code moved here. The v* tags
# from before the move belong to the old app, whose history is unrelated.
PRE_MOVE_RELEASE = "d70201f39bdd1c73a6946eba3876582b8c7d4393"
# The last commit made in pluralsh/console. PR numbers in it and its ancestors are that repository's.
PRE_MOVE_REPO = "pluralsh/console"
PRE_MOVE_HEAD = "a81119854"
DOCS_REPO = "pluralsh/documentation"

DIFF_CHAR_LIMIT = 12_000

DOCS_PATHS = [
    "src/routing/docs-structure.ts",
    "pages/overview/introduction.md",
]

NOISY_PATTERNS = re.compile(
    r"(^package-lock\.json|^js/yarn\.lock|^pnpm-lock\.yaml|^mix\.lock"
    r"|^go\.sum|\.gen\.|/generated/|/__generated__/|\.snap$"
    r"|^js/console/src/generated/)",
    re.MULTILINE,
)


# ---------------------------------------------------------------------------
# Helpers
# ---------------------------------------------------------------------------

def run(cmd):
    result = subprocess.run(cmd, capture_output=True, text=True)
    if result.returncode != 0:
        print(f"  ⚠ command failed: {' '.join(cmd)}", file=sys.stderr)
        print(f"    {result.stderr.strip()}", file=sys.stderr)
        return ""
    return result.stdout.strip()


def fetch_docs_context():
    """Fetch product documentation from the docs repo for LLM context."""
    parts = []
    for path in DOCS_PATHS:
        raw = run([
            "gh", "api",
            "-H", "Accept: application/vnd.github.raw+json",
            f"/repos/{DOCS_REPO}/contents/{path}",
        ])
        if raw:
            parts.append(f"### {path}\n{raw}")

    if not parts:
        print("  ⚠ Could not fetch docs context", file=sys.stderr)
        return ""

    return "\n\n".join(parts)


def is_release_tag(tag):
    return bool(re.fullmatch(r"v\d+\.\d+\.\d+", tag))


def get_previous_tag(current_tag):
    raw = run(["git", "tag", "--merged", current_tag, "--sort=-v:refname"])
    if not raw:
        return None
    tags = [t for t in raw.splitlines() if is_release_tag(t)]
    try:
        idx = tags.index(current_tag)
    except ValueError:
        return None
    return tags[idx + 1] if idx + 1 < len(tags) else PRE_MOVE_RELEASE


# ---------------------------------------------------------------------------
# PR collection
# ---------------------------------------------------------------------------

def collect_prs(base_tag, head_tag):
    """Return the (repository, number) of each PR merged between two tags."""
    pre_move = set(run(["git", "rev-list", f"{base_tag}..{PRE_MOVE_HEAD}"]).splitlines())
    refs: set[tuple[str, int]] = set()
    log = run([
        "git", "log", f"{base_tag}..{head_tag}",
        "--first-parent", "--format=%H %s",
    ])
    for line in log.splitlines():
        repo = PRE_MOVE_REPO if line.split(" ", 1)[0] in pre_move else REPO
        m = re.search(r"Merge pull request #(\d+)", line)
        if m:
            refs.add((repo, int(m.group(1))))
        m = re.search(r"\(#(\d+)\)\s*$", line)
        if m:
            refs.add((repo, int(m.group(1))))
    return refs


def pr_order(ref):
    """Sort key, oldest first: numbers only compare within a repository."""
    repo, number = ref
    return repo != PRE_MOVE_REPO, number


def fetch_pr_details(refs):
    prs = []
    for repo, num in sorted(refs, key=pr_order):
        raw = run([
            "gh", "pr", "view", str(num), "--repo", repo,
            "--json", "number,title,body,labels,author,url",
        ])
        if raw:
            prs.append({**json.loads(raw), "repo": repo})
    return prs


# ---------------------------------------------------------------------------
# Diff retrieval
# ---------------------------------------------------------------------------

def filter_diff(diff_text):
    """Drop hunks for lockfiles, generated code, and snapshots."""
    filtered_hunks = []
    current_hunk = []
    skip = False

    for line in diff_text.splitlines(keepends=True):
        if line.startswith("diff --git"):
            if current_hunk and not skip:
                filtered_hunks.append("".join(current_hunk))
            current_hunk = [line]
            file_path = line.split(" b/")[-1].strip() if " b/" in line else ""
            skip = bool(NOISY_PATTERNS.search(file_path))
        else:
            current_hunk.append(line)

    if current_hunk and not skip:
        filtered_hunks.append("".join(current_hunk))

    return "".join(filtered_hunks)


def fetch_pr_diff(repo, pr_number):
    """Return a filtered, truncated diff and a file list for a PR."""
    file_list = run(["gh", "pr", "diff", str(pr_number), "--repo", repo, "--name-only"])
    raw_diff = run(["gh", "pr", "diff", str(pr_number), "--repo", repo])

    diff = filter_diff(raw_diff) if raw_diff else ""

    if len(diff) > DIFF_CHAR_LIMIT:
        diff = diff[:DIFF_CHAR_LIMIT] + "\n\n... (diff truncated) ..."

    return file_list, diff


# ---------------------------------------------------------------------------
# Fallback description extraction (no API key)
# ---------------------------------------------------------------------------

def extract_description(body):
    if not body:
        return ""
    text = re.sub(r"<!--.*?-->", "", body, flags=re.DOTALL)
    for marker in ("## Test Plan", "## Checklist", "## test plan", "## checklist"):
        idx = text.find(marker)
        if idx != -1:
            text = text[:idx]
    text = re.sub(r"Plural Flow:.*$", "", text, flags=re.MULTILINE)
    text = text.strip()
    text = re.sub(r"\n{3,}", "\n\n", text)
    return text


# ---------------------------------------------------------------------------
# LLM summarisation
# ---------------------------------------------------------------------------

def llm_summarize(title, file_list, diff, api_key, model, docs_context=""):
    """Send the diff to the LLM and return a release-note summary."""
    import urllib.request

    system = (
        "You are writing release notes for Plural. Use the product documentation below "
        "to understand the product's terminology, features, and architecture "
        "so your summaries are accurate and consistent.\n\n"
        + docs_context
    )

    prompt = (
        "Below is the title and git diff for a single pull request. Write a "
        "1-3 sentence summary suitable for a release note. Focus on *what* "
        "changed from the user's perspective and *why* it matters. Be specific "
        "about the feature or fix — avoid generic filler. Do not start with "
        "'This PR' or 'This change'.\n\n"
        f"## PR Title\n{title}\n\n"
        f"## Files Changed\n```\n{file_list}\n```\n\n"
        f"## Diff\n```diff\n{diff}\n```"
    )

    messages = []
    if docs_context:
        messages.append({"role": "system", "content": system})
    messages.append({"role": "user", "content": prompt})

    payload = json.dumps({
        "model": model,
        "messages": messages,
        "max_tokens": 200,
        "temperature": 0.3,
    }).encode()

    req = urllib.request.Request(
        "https://api.openai.com/v1/chat/completions",
        data=payload,
        headers={
            "Authorization": f"Bearer {api_key}",
            "Content-Type": "application/json",
        },
    )

    with urllib.request.urlopen(req, timeout=60) as resp:
        result = json.loads(resp.read())
        return result["choices"][0]["message"]["content"].strip()


def _summarize_one(pr, api_key, model, docs_context):
    """Fetch diff and call LLM for a single PR. Returns (url, summary)."""
    number = pr["number"]
    title = pr.get("title", "")
    print(f"  #{number}: fetching diff …", file=sys.stderr)

    file_list, diff = fetch_pr_diff(pr["repo"], number)
    if not diff:
        print(f"  #{number}: empty diff, skipping", file=sys.stderr)
        return pr["url"], None

    try:
        summary = llm_summarize(title, file_list, diff, api_key, model, docs_context)
        print(f"  #{number}: ✓ summarized", file=sys.stderr)
        return pr["url"], summary
    except Exception as exc:
        print(f"  #{number}: ⚠ LLM failed: {exc}", file=sys.stderr)
        return pr["url"], None


def summarize_prs(prs, api_key, model):
    """Generate LLM summaries from diffs, processing PRs concurrently."""
    print("Fetching product documentation for context …", file=sys.stderr)
    docs_context = fetch_docs_context()
    if docs_context:
        print(f"  ✓ loaded {len(docs_context)} chars of docs context", file=sys.stderr)

    summaries: dict[str, str] = {}
    workers = min(len(prs), 4)

    with ThreadPoolExecutor(max_workers=workers) as pool:
        futures = {
            pool.submit(_summarize_one, pr, api_key, model, docs_context): pr
            for pr in prs
        }
        for future in as_completed(futures):
            url, summary = future.result()
            if summary:
                summaries[url] = summary

    return summaries


# ---------------------------------------------------------------------------
# Formatting
# ---------------------------------------------------------------------------

def label_names(pr):
    return {l.get("name", "") for l in pr.get("labels", [])}


def categorize(prs):
    buckets: dict[str, list] = {name: [] for name, _ in CATEGORIES}
    buckets["Other Changes"] = []

    for pr in prs:
        labels = label_names(pr)
        if labels & EXCLUDED_LABELS:
            continue
        placed = False
        for cat_name, cat_labels in CATEGORIES:
            if labels & cat_labels:
                buckets[cat_name].append(pr)
                placed = True
                break
        if not placed:
            buckets["Other Changes"].append(pr)

    return buckets


def format_entry(pr, summary=None):
    title = pr.get("title", "")
    number = pr["number"]
    url = pr.get("url", f"https://github.com/{REPO}/pull/{number}")
    author = pr.get("author", {}).get("login", "")

    desc = summary or extract_description(pr.get("body", ""))

    line = f"* **{title}** ([#{number}]({url}))"
    if author:
        line += f" by @{author}"

    if desc:
        quoted = "\n".join(f"  > {s}" for s in desc.splitlines())
        line += f"\n\n{quoted}"

    line += "\n"
    return line


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------

def generate(current_tag, limit=None):
    prev_tag = get_previous_tag(current_tag)
    if not prev_tag:
        print("Could not determine previous tag", file=sys.stderr)
        sys.exit(1)

    print(f"Generating notes: {prev_tag} → {current_tag}", file=sys.stderr)

    refs = collect_prs(prev_tag, current_tag)
    if not refs:
        return f"# {current_tag}\n\nNo pull requests found in this release.\n"

    if limit:
        refs = set(sorted(refs, key=pr_order, reverse=True)[:limit])

    print(f"Found {len(refs)} PR(s)", file=sys.stderr)
    prs = fetch_pr_details(refs)

    api_key = os.environ.get("OPENAI_API_KEY")
    model = os.environ.get("OPENAI_MODEL", "gpt-4o-mini")

    if api_key:
        print("LLM enabled — generating summaries from diffs", file=sys.stderr)
        llm = summarize_prs(prs, api_key, model)
    else:
        print("No OPENAI_API_KEY — falling back to PR body descriptions", file=sys.stderr)
        llm = {}

    buckets = categorize(prs)
    lines = []

    for cat_name, _ in CATEGORIES:
        entries = buckets.get(cat_name, [])
        if not entries:
            continue
        lines.append(f"## {cat_name}\n")
        for pr in entries:
            lines.append(format_entry(pr, llm.get(pr["url"])))
        lines.append("")

    other = buckets.get("Other Changes", [])
    if other:
        lines.append("## Other Changes\n")
        for pr in other:
            lines.append(format_entry(pr, llm.get(pr["url"])))
        lines.append("")

    compare = f"https://github.com/{REPO}/compare/{prev_tag}...{current_tag}"
    lines.append(
        f"**Full Changelog**: [{prev_tag}...{current_tag}]({compare})"
    )

    return "\n".join(lines)


def write_release_file(tag, notes, releases_dir="releases"):
    """Write per-version release notes to releases/<tag>.md."""
    os.makedirs(releases_dir, exist_ok=True)
    path = os.path.join(releases_dir, f"{tag}.md")

    header = f"# {tag}\n\n"
    with open(path, "w") as f:
        f.write(header + notes + "\n")

    print(f"Wrote {path}", file=sys.stderr)
    return path


def update_changelog(tag, release_path, changelog_path="CHANGELOG.md"):
    """Prepend a link to the new release file at the top of the changelog."""
    link = f"- [{tag}]({release_path})\n"

    if os.path.exists(changelog_path):
        with open(changelog_path, "r") as f:
            existing = f.read()
    else:
        existing = "# Changelog\n\nLinks to release notes for each version.\n\n"

    if f"]({release_path})" in existing:
        print(f"{tag} link already present in {changelog_path}", file=sys.stderr)
        return

    if existing.lstrip().startswith("# "):
        head, _, tail = existing.partition("\n")
        body = tail.lstrip("\n")
        new_content = f"{head}\n\n{link}{body}"
    else:
        new_content = link + existing

    with open(changelog_path, "w") as f:
        f.write(new_content)

    print(f"Updated {changelog_path}", file=sys.stderr)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Generate release notes")
    parser.add_argument("tag", nargs="?", default=os.environ.get("GITHUB_REF_NAME", ""),
                        help="Git tag to generate notes for")
    parser.add_argument("--limit", type=int, default=None,
                        help="Max number of PRs to process (most recent first)")
    parser.add_argument("--changelog", default=None,
                        help="Path to CHANGELOG.md to append a link to")
    parser.add_argument("--releases-dir", default="releases",
                        help="Directory to write per-version release notes to")
    args = parser.parse_args()

    if not args.tag:
        parser.error("tag is required (positional arg or GITHUB_REF_NAME env var)")

    notes = generate(args.tag, limit=args.limit)

    out_path = os.environ.get("RELEASE_NOTES_FILE", "release-notes.md")
    with open(out_path, "w") as f:
        f.write(notes)

    release_file = write_release_file(args.tag, notes, args.releases_dir)

    changelog_path = args.changelog or os.environ.get("CHANGELOG_FILE")
    if changelog_path:
        update_changelog(args.tag, release_file, changelog_path)

    print(notes)
