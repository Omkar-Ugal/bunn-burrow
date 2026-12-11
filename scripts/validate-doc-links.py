#!/usr/bin/env python3
import re
import sys
from pathlib import Path
from urllib.parse import unquote, urlsplit


LINK_PATTERN = re.compile(r"(?<!)\[[^]]*\]\(([^)]+)\)")


def main() -> int:
    root = Path(__file__).resolve().parents[1]
    markdown_files = [root / "README.md", *sorted((root / "docs").glob("*.md"))]
    markdown_files.extend(sorted((root / ".github").rglob("*.md")))
    missing: list[str] = []

    for markdown_file in markdown_files:
        contents = markdown_file.read_text(encoding="utf-8")
        for raw_target in LINK_PATTERN.findall(contents):
            target = raw_target.strip().split(maxsplit=1)[0].strip("<>")
            parsed = urlsplit(target)
            if parsed.scheme or parsed.netloc or not parsed.path:
                continue
            linked_path = (markdown_file.parent / unquote(parsed.path)).resolve()
            if not linked_path.exists():
                missing.append(f"{markdown_file.relative_to(root)}: {target}")

    if missing:
        print("Broken local Markdown links:", file=sys.stderr)
        print("\n".join(f"  {item}" for item in missing), file=sys.stderr)
        return 1
    print(f"Validated local Markdown links in {len(markdown_files)} files.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
