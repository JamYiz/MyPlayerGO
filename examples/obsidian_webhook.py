"""MyPlayerGO to Obsidian. Python 3.11+, standard library only."""
import argparse
import hashlib
import json
import os
import re
import secrets
from datetime import datetime
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path


def number(data, key):
    n = data.get(key, 0)
    if type(n) is not int or not 0 <= n <= 999999999:
        raise ValueError(key)
    return n


def record(folder, data):
    if data.get("event") == "webhook.test":
        return "测试成功，没有写入笔记"
    if data.get("event") != "playback.watched":
        raise ValueError("event")
    kind, title, uid = data["kind"], data["title"].strip(), data["event_id"]
    if kind not in ("movie", "episode") or not re.fullmatch(r"[A-Za-z0-9_-]{8,80}", uid):
        raise ValueError("kind or ID")
    if not title or len(title) > 500 or any(ord(c) < 32 for c in title):
        raise ValueError("title")
    date = datetime.fromisoformat(data["watched_at"])
    if date.tzinfo is None:
        raise ValueError("timestamp")
    year, tmdb = number(data, "year"), number(data, "tmdb_id")
    season, episode = number(data, "season"), number(data, "episode")
    if kind == "episode" and not episode:
        raise ValueError("episode")
    key = f"tmdb-{tmdb}" if tmdb else hashlib.sha256(f"{title}|{year}".encode()).hexdigest()[:16]
    group = "电影" if kind == "movie" else "剧集"
    safe = re.sub(r'[\\/:*?"<>|#\[\]^]', "_", title)[:56].rstrip(". ")
    suffix = f" ({year})" if year else ""
    marker = f"<!-- myplayergo:{uid} -->"
    signature = f"<!-- myplayergo-note:{kind}:{key} -->"
    # Refuse to overwrite or append to unrelated notes.
    matches = list(folder.glob(f"{group} - * - {key}.md"))
    if len(matches) > 1:
        raise OSError("ambiguous notes")
    note = matches[0] if matches else folder / f"{group} - {safe}{suffix} - {key}.md"
    if note.is_symlink() or note.resolve().parent != folder:
        raise OSError("unexpected destination")
    if note.exists():
        old = note.read_text(encoding="utf-8")
        if signature not in old:
            raise OSError("unmanaged file")
        if marker in old:
            return "重复事件，已跳过"
        prefix, mode = ("\n" if not old.endswith("\n") else ""), "a"
    else:
        heading = re.sub(r"([\\\x60*_{}\[\]<>!#|])", r"\\\1", title)
        prefix = f"---\ntags: [观影记录, {group}]\n"
        if tmdb:
            prefix += f"tmdb_id: {tmdb}\n"
        if year:
            prefix += f"year: {year}\n"
        prefix += f"---\n{signature}\n# {heading}{suffix}\n\n## 我的评价\n\n\n## 观影记录\n\n"
        mode = "x"
    part = f" · S{season:02}E{episode:02}" if kind == "episode" else ""
    with note.open(mode, encoding="utf-8", newline="\n") as out:
        out.write(f"{prefix}- {date:%Y-%m-%d %H:%M}{part} {marker}\n")
    return "已记录一次观看"


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def reply(self, status):
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def do_POST(self):
        if self.path != "/webhook":
            return self.reply(404)
        auth = self.headers.get("Authorization", "").encode()
        if not secrets.compare_digest(auth, self.server.auth):
            return self.reply(401)
        if self.headers.get_content_type() != "application/json":
            return self.reply(415)
        try:
            size = int(self.headers.get("Content-Length", "0"))
            if not 0 < size <= 16384:
                return self.reply(413)
            data = json.loads(self.rfile.read(size))
            result = record(self.server.folder, data)
        except (KeyError, ValueError, AttributeError, TypeError, RecursionError):
            return self.reply(400)
        except OSError:
            print("写入失败，请检查文件权限或同名笔记。", flush=True)
            return self.reply(500)
        print(result, flush=True)
        self.reply(204)


class LocalServer(HTTPServer):
    def get_request(self):
        conn, addr = super().get_request()
        conn.settimeout(5)
        return conn, addr


def main():
    parser = argparse.ArgumentParser(description="将已看记录写入指定库的「观影记录」子目录")
    parser.add_argument("--vault", required=True, type=Path)
    parser.add_argument("--port", type=int, default=9527)
    args = parser.parse_args()
    vault = args.vault.resolve(strict=True)
    folder = vault / "观影记录"
    if not vault.is_dir() or folder.resolve().parent != vault:
        parser.error("请选择本地笔记库目录")
    token = os.getenv("MPG_WEBHOOK_TOKEN") or secrets.token_urlsafe(32)
    with LocalServer(("127.0.0.1", args.port), Handler) as server:
        folder.mkdir(exist_ok=True)
        server.folder = folder.resolve()
        server.auth = ("Bearer " + token).encode("ascii")
        print(f"接收地址 http://127.0.0.1:{server.server_port}/webhook")
        if not os.getenv("MPG_WEBHOOK_TOKEN"):
            print("本次启动的令牌（请复制到播放器，勿分享）", token)
        print("按 Ctrl+C 停止。", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass


if __name__ == "__main__":
    main()
