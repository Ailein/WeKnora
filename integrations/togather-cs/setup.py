#!/usr/bin/env python3
"""One-shot setup for the Togather Cafe customer-service agent in WeKnora.

Migrates the openclaw togather-cs workspace into WeKnora:

  1. Create the knowledge base (markdown parsed locally, category-sized chunks).
  2. Split MENU/MENU_CN by category and STORES by branch and upload every
     knowledge document. Safe to re-run: unchanged documents are skipped and
     a document whose source text changed is replaced (matched by file name,
     compared by MD5 — the hash WeKnora stores as file_hash).
  3. Register the togather-distance MCP service (Streamable HTTP) and test it.
  4. Create (or update) the "Togather 客服" custom agent wired to the KB
     and the MCP service, with the rewritten system prompt.

Zero third-party dependencies. Authenticate with an API key, or with the
workspace owner's login (the password is read from WEKNORA_PASSWORD so it
stays out of shell history):

    python3 setup.py --api-key sk-... [--base-url http://localhost:8080]
    WEKNORA_PASSWORD=... python3 setup.py --email owner@example.com

    [--workspace ~/.openclaw/workspace-togather-cs] [--chat-model <id>]
    [--failover-model <id>|none]   chat model that takes over when the main one fails
    [--im-error-reply <text>]      what WhatsApp guests get when a turn fails anyway
    [--prune]   also delete KB documents whose source section no longer exists

Time-limited promotions and seasonal menus live in <workspace>/promotions/, one
file each, opened by a front-matter block (title, valid_from, valid_until as
YYYY-MM-DD). Only those running today (Malaysia time) are in the KB: every sync
uploads them and deletes the other "PROMO - " documents. When the end date has
not been announced, add "end_announced: no": valid_until then only decides when
the document leaves the KB, and the text tells the agent to give no end date.
sync_promotions.sh runs just that part every night, with an API key that may
only read and write the KB:

    WEKNORA_API_KEY=... python3 setup.py --promotions-only [--today YYYY-MM-DD]

The agent's config is replaced as a whole on every run, so settings made in the
UI that this script also writes are carried over from the current agent: the
chat model, the failover model and the IM error reply.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sys
import time
import urllib.error
import urllib.request
import uuid
from datetime import date, datetime, timedelta, timezone
from pathlib import Path

HERE = Path(__file__).parent

KB_NAME = "Togather 客服知识库"
MCP_SERVICE_NAME = "togather-distance"
AGENT_NAME = "Togather 客服"
# Earlier name, matched so a re-run renames that agent instead of creating a
# second one (the assistant no longer has a persona name).
LEGACY_AGENT_NAMES = ("Togather 客服小灵",)

# Sent verbatim (no per-language pick) when a turn fails even after the
# failover model: a stuck guest needs a way to reach a person, in a language
# they read. Change it with --im-error-reply or in the agent's UI.
DEFAULT_IM_ERROR_REPLY = (
    "抱歉，系统暂时出了点问题，请稍后再试，或致电 017-9887981。\n"
    "Sorry, something went wrong on our side. Please try again shortly, or call 017-9887981.\n"
    "Maaf, sistem kami menghadapi masalah. Sila cuba sebentar lagi atau hubungi 017-9887981."
)

# WeKnora disables stdio MCP for security, so the distance server runs as its
# own compose container (service `togather-distance`, Streamable HTTP). The
# hostname must be in the app's SSRF_WHITELIST.
MCP_SERVER_URL = "http://togather-distance:9310/mcp"

# Retrieval tools as named since upstream v0.8.2 (knowledge_search / grep_chunks
# became search_knowledge; list_knowledge_chunks / get_document_info became
# read_document). MCP tools are reached through discover_mcp_tools /
# call_mcp_tool and need no entry here.
ALLOWED_TOOLS = [
    "thinking",
    "search_knowledge",
    "read_document",
    "list_documents",
]

# Time-limited promotions: <workspace>/promotions/*.md, uploaded as
# "PROMO - <title>.md" while they run. A promotion leaves the KB on the first
# sync after its last day; until then the agent prompt's own date check (it
# gets today's date every turn) keeps it from being offered.
PROMO_DIR = "promotions"
PROMO_PREFIX = "PROMO - "
MALAYSIA = timezone(timedelta(hours=8))  # no daylight saving
MONTHS = ("January", "February", "March", "April", "May", "June", "July",
          "August", "September", "October", "November", "December")


class Api:
    def __init__(self, base_url: str, api_key: str = "", token: str = ""):
        self.base = base_url.rstrip("/") + "/api/v1"
        self.key = api_key
        self.token = token

    @classmethod
    def login(cls, base_url: str, email: str, password: str) -> "Api":
        api = cls(base_url)
        resp = api.request("POST", "/auth/login", {"email": email, "password": password}, auth=False)
        if not resp.get("token"):
            sys.exit(f"login failed: {resp.get('message') or resp}")
        tenant = resp.get("active_tenant") or {}
        print(f"[auth] logged in as {email} (workspace {tenant.get('id')} {tenant.get('name', '')})")
        return cls(base_url, token=resp["token"])

    def request(self, method: str, path: str, body=None, headers=None, raw=False, auth=True):
        url = self.base + path
        data = None
        hdrs = {}
        if auth:
            hdrs = {"Authorization": f"Bearer {self.token}"} if self.token else {"X-API-Key": self.key}
        if body is not None and not raw:
            data = json.dumps(body).encode("utf-8")
            hdrs["Content-Type"] = "application/json"
        elif raw:
            data = body
        if headers:
            hdrs.update(headers)
        req = urllib.request.Request(url, data=data, method=method, headers=hdrs)
        try:
            with urllib.request.urlopen(req, timeout=120) as resp:
                return json.loads(resp.read().decode("utf-8"))
        except urllib.error.HTTPError as e:
            detail = e.read().decode("utf-8", "replace")
            raise RuntimeError(f"{method} {path} -> HTTP {e.code}: {detail[:500]}") from e

    def get(self, path):
        return self.request("GET", path)

    def post(self, path, body):
        return self.request("POST", path, body)

    def put(self, path, body):
        return self.request("PUT", path, body)

    def delete(self, path):
        return self.request("DELETE", path)

    def upload_file(self, path: str, filename: str, content: bytes):
        boundary = "----weknora" + uuid.uuid4().hex
        parts = []
        parts.append(f"--{boundary}\r\n".encode())
        parts.append(
            f'Content-Disposition: form-data; name="file"; filename="{filename}"\r\n'
            "Content-Type: text/markdown\r\n\r\n".encode()
        )
        parts.append(content)
        parts.append(f"\r\n--{boundary}--\r\n".encode())
        return self.request(
            "POST", path, b"".join(parts), raw=True,
            headers={"Content-Type": f"multipart/form-data; boundary={boundary}"},
        )


# ---------- knowledge file splitting ----------

def split_by_heading(text: str, level: int):
    """Split markdown into (title, content) sections at the given heading
    level. Content preceding the first heading becomes ("", preamble)."""
    marker = "#" * level + " "
    sections, title, buf = [], "", []
    for line in text.splitlines():
        if line.startswith(marker):
            sections.append((title, "\n".join(buf).strip()))
            title, buf = line[len(marker):].strip(), [line]
        else:
            buf.append(line)
    sections.append((title, "\n".join(buf).strip()))
    return [(t, c) for t, c in sections if c]


def safe_name(title: str) -> str:
    cleaned = re.sub(r'[\\/:*?"<>|]+', " ", title).strip()
    return re.sub(r"\s+", " ", cleaned)[:80]


def collect_documents(workspace: Path):
    """Return [(filename, content)] for every knowledge document to upload."""
    docs = []

    menu = (workspace / "MENU.md").read_text(encoding="utf-8")
    for title, content in split_by_heading(menu, 1):
        name = safe_name(title) if title else "Overview"
        # Guard against duplicate category headings in the source (e.g. the
        # doubled "# Fried Rice"): merge by appending.
        docs.append((f"MENU - {name}.md", content))

    menu_cn = (workspace / "MENU_CN.md").read_text(encoding="utf-8")
    for title, content in split_by_heading(menu_cn, 1):
        name = safe_name(title) if title else "Overview"
        docs.append((f"MENU_CN - {name}.md", content))

    stores = (workspace / "STORES.md").read_text(encoding="utf-8")
    for title, content in split_by_heading(stores, 2):
        name = safe_name(title) if title else "Overview"
        docs.append((f"STORES - {name}.md", content))

    for fname in ("FAQ.md", "POLICY.md", "MEMBERSHIP.md", "TOP_10.md", "BRAND.md"):
        docs.append((fname, (workspace / fname).read_text(encoding="utf-8")))

    # Merge duplicate filenames (doubled headings) instead of uploading twice.
    merged: dict[str, str] = {}
    for fname, content in docs:
        merged[fname] = merged[fname] + "\n\n" + content if fname in merged else content
    return list(merged.items())


def today_in_malaysia() -> date:
    return datetime.now(MALAYSIA).date()


def long_date(d: date) -> str:
    return f"{d.day} {MONTHS[d.month - 1]} {d.year}"


def read_promotion(path: Path):
    """Parse a promotions/*.md file into (title, valid_from, valid_until,
    end_announced, body). Other front-matter keys are notes for maintainers and
    never reach the knowledge base."""
    lines = path.read_text(encoding="utf-8").splitlines()
    if not lines or lines[0].strip() != "---":
        sys.exit(f"{path}: a promotion file starts with a --- front-matter block")
    end = next((i for i in range(1, len(lines)) if lines[i].strip() == "---"), 0)
    if not end:
        sys.exit(f"{path}: the front-matter block has no closing ---")
    meta = {}
    for line in lines[1:end]:
        key, sep, value = line.partition(":")
        if sep:
            meta[key.strip()] = value.strip()
    try:
        start = date.fromisoformat(meta["valid_from"])
        until = date.fromisoformat(meta["valid_until"])
    except (KeyError, ValueError):
        sys.exit(f"{path}: needs valid_from and valid_until as YYYY-MM-DD")
    if until < start:
        sys.exit(f"{path}: valid_until is before valid_from")
    announced = meta.get("end_announced", "yes").lower()
    if announced not in ("yes", "no"):
        sys.exit(f"{path}: end_announced is yes or no")
    body = "\n".join(lines[end + 1:]).strip()
    if not body:
        sys.exit(f"{path}: no text after the front matter")
    return meta.get("title") or path.stem, start, until, announced == "yes", body


def collect_promotions(workspace: Path, today: date):
    """Return [(filename, content)] for the promotions running on `today`.

    The validity line is written from the front matter, under the document's
    first heading, so the dates the agent reads are the dates the sync keeps. An
    end date nobody announced stays out of the text: the agent would quote it."""
    folder = workspace / PROMO_DIR
    docs, seen = [], {}
    for path in sorted(folder.glob("*.md")) if folder.is_dir() else []:
        title, start, until, end_announced, body = read_promotion(path)
        fname = f"{PROMO_PREFIX}{safe_name(title)}.md"
        if fname in seen:
            sys.exit(f"{path}: same title as {seen[fname]}")
        seen[fname] = path.name
        if not start <= today <= until:
            state = f"ended {until}" if today > until else f"starts {start}"
            print(f"[promo] {path.name}: {state}, kept out of the knowledge base")
            continue
        if end_announced:
            validity = (f"Valid {long_date(start)} to {long_date(until)}, both days included (Malaysia time). "
                        "Not available before or after these dates.")
        else:
            validity = ("Available now, for a limited time. The end date has not been announced: "
                        "never give or guess one.")
        head, _, rest = body.partition("\n")
        if head.startswith("#"):
            content = f"{head}\n\n{validity}" + (f"\n\n{rest.strip()}" if rest.strip() else "")
        else:
            content = f"{validity}\n\n{body}"
        docs.append((fname, content + "\n"))
        print(f"[promo] {path.name}: running until {until}"
              + ("" if end_announced else " (end date not announced to guests)"))
    return docs


# ---------- setup steps ----------

def find_kb(api: Api, name: str) -> str:
    for kb in api.get("/knowledge-bases").get("data") or []:
        if kb.get("name") == name:
            return kb["id"]
    return ""


def ensure_kb(api: Api, embedding_model: str, summary_model: str, name: str = KB_NAME) -> str:
    kb_id = find_kb(api, name)
    if kb_id:
        print(f"[kb] reuse existing: {kb_id}")
        return kb_id
    body = {
        "name": name,
        "description": "Togather Cafe 菜单、门店、政策、FAQ、会员知识（自 openclaw togather-cs workspace 迁移）",
        "type": "document",
        "embedding_model_id": embedding_model,
        "summary_model_id": summary_model,
        "chunking_config": {
            "chunk_size": 2000,
            "chunk_overlap": 100,
            "enable_parent_child": True,
            "parent_chunk_size": 4096,
            "child_chunk_size": 384,
            "separators": ["\n\n", "\n", "。", "！", "？", ";", "；"],
            "strategy": "auto",
            # Parse markdown locally; the cloud parser is unnecessary for
            # these small hand-written files.
            "parser_engine_rules": [{"engine": "builtin", "file_types": ["md", "markdown"]}],
        },
    }
    kb = api.post("/knowledge-bases", body)["data"]
    print(f"[kb] created: {kb['id']}")
    return kb["id"]


def existing_knowledge(api: Api, kb_id: str):
    """Map file name -> list of {id, file_hash} for the KB's documents. A
    document already being deleted counts as gone."""
    found: dict[str, list] = {}
    page = 1
    while True:
        resp = api.get(f"/knowledge-bases/{kb_id}/knowledge?page={page}&page_size=100")
        items = resp.get("data") or []
        for item in items:
            if item.get("parse_status") == "deleting":
                continue
            name = item.get("file_name") or item.get("title") or ""
            found.setdefault(name, []).append({"id": item["id"], "file_hash": item.get("file_hash") or ""})
        total = resp.get("total", 0)
        if page * 100 >= total or not items:
            return found
        page += 1


def wait_until_deleted(api: Api, kb_id: str, ids, timeout: float = 120):
    """WeKnora deletes a document in a background task and lists it as usual
    until the task picks it up. Wait for that, or a sync started right after
    this one would find the old document, skip it as unchanged, and then lose
    it to the queued delete."""
    pending = set(ids)
    deadline = time.time() + timeout
    while pending and time.time() < deadline:
        time.sleep(2)
        pending &= {d["id"] for docs in existing_knowledge(api, kb_id).values() for d in docs}
    if pending:
        print(f"[doc] WARNING: {len(pending)} deletion(s) still queued after {int(timeout)}s")


def upload_documents(api: Api, kb_id: str, docs, prune: bool = False, only_prefix: str = ""):
    """Make the KB's documents match `docs`. With only_prefix, documents whose
    names lack it are left alone (a promotions-only sync)."""
    present = existing_knowledge(api, kb_id)
    if only_prefix:
        present = {name: v for name, v in present.items() if name.startswith(only_prefix)}
    uploaded = replaced = skipped = removed = 0
    deleted = []
    for fname, content in docs:
        data = content.encode("utf-8")
        digest = hashlib.md5(data).hexdigest()  # what WeKnora stores as file_hash
        olds = present.get(fname) or []
        if olds and any(o["file_hash"] == digest for o in olds) and len(olds) == 1:
            skipped += 1
            continue
        for old in olds:  # source text changed (or duplicates): replace
            api.delete(f"/knowledge/{old['id']}")
            deleted.append(old["id"])
        api.upload_file(f"/knowledge-bases/{kb_id}/knowledge/file", fname, data)
        if olds:
            replaced += 1
            print(f"[doc] replaced {fname}")
        else:
            uploaded += 1
            print(f"[doc] uploaded {fname}")
        time.sleep(0.2)  # keep the async parse queue civilised
    stale = sorted(set(present) - {f for f, _ in docs})
    for fname in stale:
        promo = fname.startswith(PROMO_PREFIX)  # promotions folder owns these: always removed
        if prune or promo:
            for old in present[fname]:
                api.delete(f"/knowledge/{old['id']}")
                deleted.append(old["id"])
            removed += 1
            print(f"[doc] removed {fname} "
                  f"({'promotion not running today' if promo else 'no longer in the workspace'})")
        else:
            print(f"[doc] WARNING: {fname} is in the KB but no longer in the workspace "
                  "(re-run with --prune to delete it)")
    if deleted:
        wait_until_deleted(api, kb_id, deleted)
    print(f"[doc] done: {uploaded} uploaded, {replaced} replaced, {skipped} unchanged, {removed} removed")


def ensure_mcp_service(api: Api) -> str:
    services = api.get("/mcp-services").get("data") or []
    svc = next((s for s in services if s.get("name") == MCP_SERVICE_NAME), None)
    if svc:
        print(f"[mcp] reuse existing: {svc['id']}")
        return svc["id"]
    body = {
        "name": MCP_SERVICE_NAME,
        "description": "查询距离客人最近的 Togather 门店（地址/邮编/Google Maps 链接/WhatsApp 定位）",
        "enabled": True,
        "transport_type": "http-streamable",
        "url": MCP_SERVER_URL,
    }
    svc = api.post("/mcp-services", body)["data"]
    print(f"[mcp] created: {svc['id']}")
    try:
        result = api.post(f"/mcp-services/{svc['id']}/test", {})
        print(f"[mcp] connection test: {json.dumps(result.get('data'), ensure_ascii=False)[:200]}")
    except RuntimeError as e:
        print(f"[mcp] WARNING: connection test failed — {e}\n"
              "      (expected until the togather-distance container is up and SSRF_WHITELIST applied)")
    return svc["id"]


def ensure_agent(api: Api, kb_id: str, mcp_id: str, chat_model: str,
                 rerank_model: str, asr_model: str, vlm_model: str,
                 failover_model: str = "", im_error_reply: str = "") -> str:
    prompt = (HERE / "system_prompt.md").read_text(encoding="utf-8")
    agents = api.get("/agents").get("data") or []
    existing = next((a for a in agents if a.get("name") == AGENT_NAME), None) or \
        next((a for a in agents if a.get("name") in LEGACY_AGENT_NAMES), None)
    current = (existing or {}).get("config") or {}
    if existing and not chat_model:
        # Re-runs keep whatever chat model the agent was switched to.
        chat_model = current.get("model_id") or ""
    if not chat_model:
        sys.exit("no chat model: pass --chat-model <id> (see [models] above)")
    # The same for the failover model ("none" clears it) and the error reply.
    if not failover_model:
        failover_model = current.get("failover_model_id") or ""
    elif failover_model == "none":
        failover_model = ""
    if failover_model == chat_model:
        print("[agent] WARNING: failover model equals the chat model; failover disabled")
        failover_model = ""
    im_error_reply = im_error_reply or current.get("im_error_reply") or DEFAULT_IM_ERROR_REPLY
    config = {
        "agent_mode": "smart-reasoning",
        "agent_type": "custom",
        "system_prompt": prompt,
        "model_id": chat_model,
        # Takes the turn over when the chat model errors, is rate-limited or
        # stalls past its retries (internal/agent/failover.go).
        "failover_model_id": failover_model,
        # What a guest gets when a turn fails anyway (internal/im/reply_text.go).
        "im_error_reply": im_error_reply,
        "rerank_model_id": rerank_model,
        # Low temperature: menu listings must be copied verbatim from retrieved
        # documents; at 0.7 the model drifted mid-table and invented items.
        "temperature": 0.3,
        "max_iterations": 10,
        # WhatsApp threads run long (complaint intake asks several questions):
        # keep more context than the default 5 turns.
        "history_turns": 10,
        # The model must call at least one tool on round 1 (tool_choice=
        # "required"): stops it answering menu questions from memory with
        # fabricated items. Prompt-only guards proved unreliable here.
        "force_tool_first_round": True,
        "allowed_tools": ALLOWED_TOOLS,
        "mcp_selection_mode": "selected",
        "mcp_services": [mcp_id],
        "kb_selection_mode": "selected",
        "knowledge_bases": [kb_id],
        "citation_enabled": False,
    }
    if asr_model:
        # WhatsApp voice notes get transcribed with this model before QA
        # (internal/im/voice.go requires both fields on the agent).
        config["audio_upload_enabled"] = True
        config["asr_model_id"] = asr_model
    if vlm_model:
        # Guests send photos (complaints, receipts, menu screenshots). A
        # text-only chat model gets them as a VLM description instead of
        # silently losing them (composeAgentImageQuery).
        config["image_upload_enabled"] = True
        config["vlm_model_id"] = vlm_model
    body = {
        "name": AGENT_NAME,
        "description": "Togather Cafe WhatsApp 智能客服（三语：EN/中文/BM），知识库 + 最近门店查询",
        "avatar": "🍽️",
        "config": config,
    }
    if existing:
        api.put(f"/agents/{existing['id']}", body)
        print(f"[agent] updated: {existing['id']} (model {chat_model}, failover {failover_model or 'none'})")
        return existing["id"]
    agent = api.post("/agents", body)["data"]
    print(f"[agent] created: {agent['id']} (model {chat_model}, failover {failover_model or 'none'})")
    return agent["id"]


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--api-key", default=os.environ.get("WEKNORA_API_KEY", ""))
    ap.add_argument("--email", default="", help="log in as this user instead of --api-key "
                    "(password from WEKNORA_PASSWORD)")
    ap.add_argument("--base-url", default="http://localhost:8080")
    ap.add_argument("--workspace", default=str(Path.home() / ".openclaw/workspace-togather-cs"))
    ap.add_argument("--chat-model", default="", help="chat model id (default: keep the agent's "
                    "current model; on first creation required unless a minimax model exists)")
    ap.add_argument("--failover-model", default="", help="chat model id that takes over a turn when "
                    "the chat model fails (default: keep the agent's current one; 'none' clears it)")
    ap.add_argument("--im-error-reply", default="", help="text WhatsApp guests get when a turn fails "
                    "(default: keep the agent's current one, else a built-in trilingual text)")
    ap.add_argument("--embedding-model", default="", help="embedding model id (default: auto-pick)")
    ap.add_argument("--summary-model", default="", help="KB document-summary model id "
                    "(default: a deepseek model if configured, else the chat model)")
    ap.add_argument("--vlm-model", default="", help="vision model id for guest photos (default: auto-pick)")
    ap.add_argument("--prune", action="store_true",
                    help="delete KB documents whose source section no longer exists")
    ap.add_argument("--promotions-only", action="store_true",
                    help="only sync promotions/ (upload the running ones, delete the rest); "
                    "needs nothing beyond reading and writing the KB")
    ap.add_argument("--today", type=date.fromisoformat, default=None,
                    help="YYYY-MM-DD to sync promotions for (default: today in Malaysia; for tests)")
    ap.add_argument("--kb-name", default=KB_NAME, help=f"knowledge base name (default: {KB_NAME})")
    args = ap.parse_args()

    if args.email:
        password = os.environ.get("WEKNORA_PASSWORD", "")
        if not password:
            sys.exit("set WEKNORA_PASSWORD for --email login")
        api = Api.login(args.base_url, args.email, password)
    elif args.api_key:
        api = Api(args.base_url, api_key=args.api_key)
    else:
        sys.exit("pass --api-key (or WEKNORA_API_KEY), or --email with WEKNORA_PASSWORD")
    workspace = Path(args.workspace).expanduser()
    if not workspace.is_dir():
        sys.exit(f"workspace not found: {workspace}")
    today = args.today or today_in_malaysia()

    if args.promotions_only:
        kb_id = find_kb(api, args.kb_name)
        if not kb_id:
            sys.exit(f"knowledge base not found: {args.kb_name}")
        print(f"[promo] syncing for {today} (Malaysia), knowledge base {kb_id}")
        upload_documents(api, kb_id, collect_promotions(workspace, today), only_prefix=PROMO_PREFIX)
        return

    models = api.get("/models").get("data") or []
    def pick(mtype, name_hint=None, strict=False):
        cands = [m for m in models if m.get("type") == mtype]
        if name_hint:
            for m in cands:
                if name_hint.lower() in (m.get("name") or "").lower():
                    return m["id"]
            if strict:
                return ""
        return cands[0]["id"] if cands else ""

    for m in models:
        print(f"[models] available {m.get('type'):<12} {m.get('name'):<22} {m['id']}")

    # Empty = keep the agent's current model (ensure_agent); minimax was the
    # original deployment's model and is only a first-run convenience.
    chat_model = args.chat_model or pick("KnowledgeQA", "minimax", strict=True)
    # Prefer the third-party Zhipu Embedding-3: the WeKnoraCloud free tier runs
    # out of quota on a 72-document import, and a local Ollama embedder makes
    # retrieval depend on the host keeping Ollama running.
    embedding_model = args.embedding_model or pick("Embedding", "embedding-3") or pick("Embedding")
    rerank_model = pick("Rerank")
    asr_model = pick("ASR")  # optional: enables WhatsApp voice-note transcription
    # Optional: describes guest photos for a text-only chat model. Prefer a
    # dedicated vision model over a reasoning one (slow, forced thinking).
    vlm_model = args.vlm_model or pick("VLLM", "5v") or pick("VLLM")
    if not embedding_model:
        sys.exit("need an Embedding model configured in WeKnora")
    print(f"[models] chat={chat_model or '(keep current / required on first run)'} "
          f"embedding={embedding_model} rerank={rerank_model or '(none)'} "
          f"asr={asr_model or '(none)'} vlm={vlm_model or '(none)'}")

    # The KB's summary model writes one summary per imported document (~80
    # LLM calls on a full import): prefer a cheap pay-per-token API model over
    # a subscription-backed one.
    summary_model = args.summary_model or pick("KnowledgeQA", "deepseek", strict=True) \
        or chat_model or pick("KnowledgeQA")
    kb_id = ensure_kb(api, embedding_model, summary_model, args.kb_name)
    upload_documents(api, kb_id, collect_documents(workspace) + collect_promotions(workspace, today),
                     prune=args.prune)
    mcp_id = ensure_mcp_service(api)
    agent_id = ensure_agent(api, kb_id, mcp_id, chat_model, rerank_model, asr_model, vlm_model,
                            failover_model=args.failover_model, im_error_reply=args.im_error_reply)

    print("\n=== done ===")
    print(f"knowledge base: {kb_id}\nmcp service:    {mcp_id}\nagent:          {agent_id}")
    print("Bind a WhatsApp IM channel to this agent in the WeKnora UI, scan the QR, and test.")


if __name__ == "__main__":
    main()
