#!/usr/bin/env python3
"""Print the schema and migrations for an empty MySQL test database."""

import argparse
import re
import sys
from pathlib import Path


SERVER_ROOT = Path(__file__).resolve().parents[1]
TABLE_DOCS = (
    ("人员", ("users",)),
    ("会话", ("conversations", "conversation_members")),
    ("消息", ("messages",)),
    ("设备", ("user_devices",)),
    ("消息回执", ("message_receipts",)),
)
SQL_FENCE = re.compile(r"^```sql[ \t]*\n(.*?)^```[ \t]*$", re.MULTILINE | re.DOTALL)
CREATE_TABLE = re.compile(r"CREATE TABLE IF NOT EXISTS ([a-z_]+)\s*\([^;]*\);", re.IGNORECASE)


def schema_sql(server_root: Path) -> str:
    statements = []
    for topic, expected_tables in TABLE_DOCS:
        path = server_root / "docs" / "数据库" / f"数据库表创建-{topic}.md"
        tables = []
        for block in SQL_FENCE.findall(path.read_text(encoding="utf-8")):
            match = CREATE_TABLE.fullmatch(block.strip())
            if match:
                tables.append(match.group(1).lower())
                statements.append(match.group())
        if tuple(tables) != expected_tables:
            raise ValueError(f"{path.name} 应提供建表语句 {', '.join(expected_tables)}")

    migrations = sorted((server_root / "migrations").glob("*.sql"))
    if not migrations:
        raise ValueError("找不到 MySQL 迁移文件")
    statements.extend(path.read_text(encoding="utf-8").strip() for path in migrations)
    return "\n\n".join(statements) + "\n"


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("server_root", type=Path, nargs="?", default=SERVER_ROOT)
    args = parser.parse_args()
    try:
        sys.stdout.buffer.write(schema_sql(args.server_root).encode("utf-8"))
    except (OSError, ValueError) as error:
        sys.exit(str(error))


if __name__ == "__main__":
    main()
