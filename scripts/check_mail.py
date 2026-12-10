#!/usr/bin/env python3
"""
Fast & Intelligent IMAP Mailbox Inspector for SuperBot and Antigravity.
Optimized with parallel account querying via ThreadPoolExecutor.
Modes:
  1. Default (no args): Fast formatted HTML for Telegram buttons.
  2. --deep [--limit N]: Structured JSON with subject, sender, date, unread flag and body snippets.
  3. --read <account> <id> [--folder NAME]: Prints full decoded body of a specific email.
  4. --search <query> [--days N] [--limit N]: Fast parallel search across all folders (incl. Spam) for last N days (default 120).
"""

import sys
import os
import re
import html
import json
import imaplib
import email
from datetime import datetime, timedelta, timezone
from html.parser import HTMLParser
from email.header import decode_header
from concurrent.futures import ThreadPoolExecutor

def parse_env(filepath):
    env = {}
    if not os.path.exists(filepath):
        return env
    with open(filepath, 'r', encoding='utf-8') as f:
        for line in f:
            line = line.strip()
            if not line or line.startswith('#') or '=' not in line:
                continue
            k, v = line.split('=', 1)
            env[k.strip()] = v.strip().strip("'\"")
    return env

def decode_mime(header_val):
    if not header_val:
        return ""
    decoded_fragments = decode_header(header_val)
    res = []
    for fragment, encoding in decoded_fragments:
        if isinstance(fragment, bytes):
            if encoding:
                try:
                    res.append(fragment.decode(encoding))
                except Exception:
                    res.append(fragment.decode('utf-8', errors='replace'))
            else:
                res.append(fragment.decode('utf-8', errors='replace'))
        else:
            res.append(str(fragment))
    return "".join(res)

def extract_body(msg, max_len=None):
    body = ""
    if msg.is_multipart():
        for part in msg.walk():
            ctype = part.get_content_type()
            cdispo = str(part.get('Content-Disposition'))
            if ctype == 'text/plain' and 'attachment' not in cdispo:
                try:
                    payload = part.get_payload(decode=True)
                    charset = part.get_content_charset() or 'utf-8'
                    body = payload.decode(charset, errors='replace')
                    if body:
                        break
                except Exception:
                    pass
        if not body:
            for part in msg.walk():
                ctype = part.get_content_type()
                if ctype == 'text/html':
                    try:
                        payload = part.get_payload(decode=True)
                        charset = part.get_content_charset() or 'utf-8'
                        raw = payload.decode(charset, errors='replace')
                        body = re.sub(r'<[^>]+>', ' ', raw)
                        if body:
                            break
                    except Exception:
                        pass
    else:
        try:
            payload = msg.get_payload(decode=True)
            charset = msg.get_content_charset() or 'utf-8'
            body = payload.decode(charset, errors='replace')
            if msg.get_content_type() == 'text/html':
                body = re.sub(r'<[^>]+>', ' ', body)
        except Exception:
            pass

    clean = re.sub(r'[ \t]+', ' ', body).strip()
    if max_len and len(clean) > max_len:
        return clean[:max_len] + "..."
    return clean

def get_accounts():
    env = parse_env("/opt/superbot/.env")
    if not env:
        env = parse_env("/root/vpsbot/.env")

    return {
        "gmail": {
            "name": "Gmail",
            "emoji": "🔴",
            "host": "imap.gmail.com",
            "user": env.get("GMAIL_USER", ""),
            "pass": env.get("GMAIL_APP_PASSWORD", ""),
        },
        "mailru": {
            "name": "Mail.ru",
            "emoji": "🔷",
            "host": "imap.mail.ru",
            "user": env.get("MAILRU_USER", ""),
            "pass": env.get("MAILRU_APP_PASSWORD", ""),
        }
    }

def fetch_account_deep(key, acc, limit):
    user = acc["user"]
    pwd = acc["pass"]
    host = acc["host"]

    res = {
        "name": acc["name"],
        "user": user,
        "connected": False,
        "total_count": 0,
        "unread_count": 0,
        "emails": []
    }

    if not user or not pwd:
        res["error"] = "No credentials configured"
        return key, res

    try:
        mail = imaplib.IMAP4_SSL(host, 993, timeout=8)
        mail.login(user, pwd)
        status, _ = mail.select("INBOX", readonly=True)
        if status != "OK":
            res["error"] = f"Failed to select INBOX: {status}"
            mail.logout()
            return key, res

        res["connected"] = True
        _, unread_data = mail.search(None, "UNSEEN")
        unread_ids = unread_data[0].split() if unread_data and unread_data[0] else []
        res["unread_count"] = len(unread_ids)

        _, all_data = mail.search(None, "ALL")
        all_ids = all_data[0].split() if all_data and all_data[0] else []
        res["total_count"] = len(all_ids)

        unread_set = set(unread_ids)
        target_ids = all_ids[-limit:]

        for num in reversed(target_ids):
            status, data = mail.fetch(num, '(RFC822)')
            if status != "OK" or not data:
                continue
            raw_email = data[0][1]
            msg = email.message_from_bytes(raw_email)

            subject = decode_mime(msg.get("Subject", "(без темы)"))
            sender = decode_mime(msg.get("From", ""))
            date_str = msg.get("Date", "")
            snippet = extract_body(msg, max_len=300)

            res["emails"].append({
                "id": num.decode(),
                "date": date_str,
                "sender": sender,
                "subject": subject,
                "is_unread": num in unread_set,
                "snippet": snippet
            })

        mail.close()
        mail.logout()
    except Exception as e:
        res["error"] = str(e)

    return key, res

def run_deep_check(limit=6):
    accounts = get_accounts()
    results = {}

    with ThreadPoolExecutor(max_workers=2) as executor:
        futures = [executor.submit(fetch_account_deep, k, acc, limit) for k, acc in accounts.items()]
        for f in futures:
            k, res = f.result()
            results[k] = res

    print(json.dumps(results, ensure_ascii=False, indent=2))

def read_full_email(account_key, email_id, folder="INBOX"):
    accounts = get_accounts()
    acc = accounts.get(account_key.lower())
    if not acc:
        print(f"Unknown account '{account_key}'. Use 'gmail' or 'mailru'.")
        return

    user = acc["user"]
    pwd = acc["pass"]
    host = acc["host"]

    try:
        mail = imaplib.IMAP4_SSL(host, 993, timeout=10)
        mail.login(user, pwd)
        target_folder = f'"{folder}"' if any(c in folder for c in (' ', '/', '&')) and not folder.startswith('"') else folder
        mail.select(target_folder, readonly=True)
        status, data = mail.fetch(email_id.encode(), '(RFC822)')
        if status != "OK" or not data or not isinstance(data[0], tuple):
            print(f"Email ID {email_id} not found in {folder}.")
            return

        msg = email.message_from_bytes(data[0][1])
        sender = decode_mime(msg.get("From", ""))
        subject = decode_mime(msg.get("Subject", ""))
        date_str = msg.get("Date", "")
        body = extract_body(msg, max_len=None)

        print(f"From: {sender}")
        print(f"Subject: {subject}")
        print(f"Date: {date_str}")
        print("-" * 50)
        print(body)

        mail.close()
        mail.logout()
    except Exception as e:
        print(f"Error reading email: {e}")


class _LinkParser(HTMLParser):
    """Extracts human-readable text and meaningful links from HTML email bodies."""

    def __init__(self):
        super().__init__()
        self._skip = 0
        self.text_parts = []
        self.links = []
        self._href = None
        self._label = []

    def handle_starttag(self, tag, attrs):
        if tag in ("style", "script", "head"):
            self._skip += 1
        elif tag == "a":
            self._href = dict(attrs).get("href")
            self._label = []
        elif tag in ("p", "br", "div", "li", "tr", "h1", "h2", "h3"):
            self.text_parts.append("\n")

    def handle_endtag(self, tag):
        if tag in ("style", "script", "head") and self._skip > 0:
            self._skip -= 1
        elif tag == "a":
            if self._href:
                low = self._href.lower()
                if low.startswith(("http://", "https://")) and "w3.org" not in low and "unsubscribe" not in low:
                    lbl = " ".join("".join(self._label).split())
                    self.links.append({"label": lbl[:60], "url": self._href})
            self._href = None
            self._label = []

    def handle_data(self, data):
        if self._skip == 0:
            self.text_parts.append(data)
            if self._href is not None:
                self._label.append(data)


def _extract_readable_and_links(msg, max_len=600):
    """Returns clean body text and extracted HTTP links from a message."""
    plain, html_txt, links = [], [], []
    for part in (msg.walk() if msg.is_multipart() else [msg]):
        ct = part.get_content_type()
        if "attachment" in str(part.get("Content-Disposition")):
            continue
        raw = part.get_payload(decode=True)
        if not raw:
            continue
        cs = part.get_content_charset() or "utf-8"
        text = raw.decode(cs, errors="replace")
        if ct == "text/plain":
            plain.append(text.strip())
        elif ct == "text/html":
            parser = _LinkParser()
            parser.feed(text)
            cleaned = re.sub(r"[ \t]+", " ", "".join(parser.text_parts))
            cleaned = re.sub(r"\n\s*\n+", "\n", cleaned).strip()
            html_txt.append(cleaned)
            links.extend(parser.links)

    body = "\n".join(plain) if plain else "\n".join(html_txt)
    if max_len and len(body) > max_len:
        body = body[:max_len] + "..."
    # Deduplicate links preserving order
    seen_urls = set()
    unique_links = []
    for lk in links:
        if lk["url"] not in seen_urls:
            seen_urls.add(lk["url"])
            unique_links.append(lk)
    return body, unique_links[:10]


def _select_search_folders(key, raw_folder_lines):
    """Chooses non-overlapping folders covering Inbox, Spam, Trash, Sent, Newsletters, etc."""
    folders = []
    for line in raw_folder_lines:
        if "\\Noselect" in line:
            continue
        m = re.search(r'"([^"]+)"\s*$|(\S+)\s*$', line)
        fname = (m.group(1) or m.group(2)) if m else line
        # On Gmail, \All covers INBOX + Important + Sent + Archived; plus add \Junk (Spam) and \Trash.
        if key == "gmail":
            if any(flag in line for flag in ("\\All", "\\Junk", "\\Trash")):
                folders.append((line, fname))
        else:
            folders.append((line, fname))
    if key == "gmail" and not folders:
        return [("", "INBOX")]
    return folders


def _friendly_folder_name(raw_line, fname):
    if "\\All" in raw_line:
        return "All Mail (Вся почта)"
    if "\\Junk" in raw_line or "\\Spam" in raw_line:
        return "Spam (Спам)"
    if "\\Trash" in raw_line:
        return "Trash (Корзина)"
    if "\\Sent" in raw_line:
        return "Sent (Отправленные)"
    if "\\Drafts" in raw_line:
        return "Drafts (Черновики)"
    return fname


def _search_account_folder(mail, key, raw_line, fname, terms, since_imap, limit_per_folder):
    """Searches a single folder since date using fast indexed IMAP header search."""
    target = f'"{fname}"' if any(c in fname for c in (" ", "/", "&")) else fname
    st, _ = mail.select(target, readonly=True)
    if st != "OK":
        return []

    matched_ids = set()
    has_non_ascii = any(not t.isascii() for t in terms)

    for term in terms:
        if term.isascii():
            # Indexed FROM / SUBJECT lookup (<0.2s per folder). Also search TEXT on Gmail (Google indexes it).
            criteria = f'(SINCE "{since_imap}" OR FROM "{term}" SUBJECT "{term}")'
            try:
                s_st, s_data = mail.search(None, criteria)
                if s_st == "OK" and s_data and s_data[0]:
                    matched_ids.update(s_data[0].split())
            except Exception:
                pass
            if key == "gmail":
                try:
                    s_st, s_data = mail.search(None, f'(SINCE "{since_imap}" TEXT "{term}")')
                    if s_st == "OK" and s_data and s_data[0]:
                        matched_ids.update(s_data[0].split())
                except Exception:
                    pass
        else:
            # Try server-side UTF-8 search first (supported by Gmail & modern IMAP)
            try:
                mail.literal = term.encode("utf-8")
                s_st, s_data = mail.search("UTF-8", f'(SINCE "{since_imap}" OR FROM', None)
            except Exception:
                s_st = "NO"
            if s_st == "OK" and s_data and s_data[0]:
                matched_ids.update(s_data[0].split())

    # Fallback header scan only if a non-ASCII term was requested and server UTF-8 wasn't enough
    if has_non_ascii and not matched_ids:
        s_st, all_recent = mail.search(None, f'(SINCE "{since_imap}")')
        if s_st == "OK" and all_recent and all_recent[0]:
            recent_ids = all_recent[0].split()[-300:]
            for idx in range(0, len(recent_ids), 100):
                chunk = recent_ids[idx:idx + 100]
                try:
                    f_st, f_data = mail.fetch(b",".join(chunk), "(BODY.PEEK[HEADER.FIELDS (FROM SUBJECT)])")
                    if f_st != "OK" or not f_data:
                        continue
                    for item in f_data:
                        if not isinstance(item, tuple):
                            continue
                        meta = item[0].decode("utf-8", errors="replace")
                        m_id = re.match(r"(\d+)\s+", meta)
                        if not m_id:
                            continue
                        hdr = email.message_from_bytes(item[1])
                        hay = (decode_mime(hdr.get("From", "")) + "\n" + decode_mime(hdr.get("Subject", ""))).lower()
                        if any(t in hay for t in terms):
                            matched_ids.add(m_id.group(1).encode())
                except Exception:
                    pass

    if not matched_ids:
        return []

    sorted_ids = sorted(matched_ids, key=lambda x: int(x), reverse=True)[:limit_per_folder]
    folder_label = _friendly_folder_name(raw_line, fname)
    items = []
    f_st, f_data = mail.fetch(b",".join(sorted_ids), "(RFC822)")
    if f_st != "OK" or not f_data:
        return []
    for item in f_data:
        if not isinstance(item, tuple):
            continue
        meta = item[0].decode("utf-8", errors="replace")
        m_id = re.match(r"(\d+)\s+", meta)
        eid = m_id.group(1) if m_id else ""
        msg = email.message_from_bytes(item[1])
        body, links = _extract_readable_and_links(msg, max_len=600)
        items.append({
            "id": eid,
            "folder": folder_label,
            "raw_folder": fname,
            "date": msg.get("Date", ""),
            "sender": decode_mime(msg.get("From", "")),
            "subject": decode_mime(msg.get("Subject", "")),
            "snippet": body,
            "links": links,
        })
    items.sort(key=lambda x: int(x["id"]) if x["id"].isdigit() else 0, reverse=True)
    return items


def search_account_recent(key, acc, terms, since_imap, limit):
    res = {
        "name": acc["name"],
        "user": acc["user"],
        "connected": False,
        "folders_checked": [],
        "matches": [],
    }
    if not acc["user"] or not acc["pass"]:
        res["error"] = "No credentials configured"
        return key, res

    try:
        mail = imaplib.IMAP4_SSL(acc["host"], 993, timeout=15)
        mail.login(acc["user"], acc["pass"])
        res["connected"] = True
        st, raw_folders = mail.list()
        if st == "OK" and raw_folders:
            folder_lines = [f.decode("utf-8", errors="replace") for f in raw_folders]
            selected = _select_search_folders(key, folder_lines)
        else:
            selected = [("", "INBOX")]

        seen_msg_keys = set()
        for raw_line, fname in selected:
            res["folders_checked"].append(_friendly_folder_name(raw_line, fname))
            hits = _search_account_folder(mail, key, raw_line, fname, terms, since_imap, limit)
            for h in hits:
                dedup = (h["date"], h["sender"], h["subject"])
                if dedup in seen_msg_keys:
                    continue
                seen_msg_keys.add(dedup)
                res["matches"].append(h)

        mail.logout()
    except Exception as e:
        res["error"] = str(e)
    return key, res


def run_search(query, days=120, limit=20):
    """Fast parallel search across all mailbox folders (incl. Spam) for the last N days."""
    terms = [t.strip().lower() for t in re.split(r"[,|]+", query) if t.strip()]
    if not terms:
        terms = [query.strip().lower()]
    since_dt = datetime.now(timezone.utc) - timedelta(days=days)
    # IMAP SINCE date requires English month abbreviation regardless of system locale
    months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"]
    since_imap = f"{since_dt.day:02d}-{months[since_dt.month - 1]}-{since_dt.year}"

    accounts = get_accounts()
    results = {"query": query, "days": days, "since": since_imap, "accounts": {}}
    with ThreadPoolExecutor(max_workers=2) as executor:
        futures = [executor.submit(search_account_recent, k, acc, terms, since_imap, limit) for k, acc in accounts.items()]
        for f in futures:
            k, res = f.result()
            results["accounts"][k] = res
    try:
        print(json.dumps(results, ensure_ascii=False, indent=2))
    except BrokenPipeError:
        pass

def fetch_account_html(key, acc, limit):
    name = acc["name"]
    emoji = acc["emoji"]
    host = acc["host"]
    user = acc["user"]
    pwd = acc["pass"]

    lines = [f"{emoji} <b>{name}</b> (<code>{html.escape(user)}</code>)"]
    if not user or not pwd:
        lines.append("└ ⚠️ <i>Учетные данные не заданы в .env</i>\n")
        return key, lines

    try:
        mail = imaplib.IMAP4_SSL(host, 993, timeout=8)
        mail.login(user, pwd)
        status, _ = mail.select("INBOX", readonly=True)
        if status != "OK":
            lines.append(f"└ ❌ <i>Не удалось открыть INBOX: {status}</i>\n")
            mail.logout()
            return key, lines

        status, unseen_data = mail.search(None, "UNSEEN")
        unseen_ids = unseen_data[0].split() if status == "OK" and unseen_data[0] else []

        status, all_data = mail.search(None, "ALL")
        all_ids = all_data[0].split() if status == "OK" and all_data[0] else []

        lines.append(f"├ <b>Всего писем:</b> <code>{len(all_ids):,}</code> | <b>Непрочитанных:</b> <code>{len(unseen_ids):,}</code>")

        target_ids = all_ids[-limit:]
        if not target_ids:
            lines.append("└ 📭 <i>Папка входящих пуста</i>\n")
            mail.logout()
            return key, lines

        lines.append("└ <b>Последние входящие:</b>")
        for num in reversed(target_ids):
            status, data = mail.fetch(num, '(RFC822.HEADER)')
            if status != "OK":
                continue
            raw_email = data[0][1]
            msg = email.message_from_bytes(raw_email)
            subject = decode_mime(msg.get("Subject", "(без темы)"))
            sender = decode_mime(msg.get("From", ""))
            date_val = msg.get("Date", "")

            is_new = "🔴 " if num in unseen_ids else "⚪ "
            if len(sender) > 40:
                sender = sender[:38] + "…"
            if len(subject) > 60:
                subject = subject[:58] + "…"

            clean_sender = html.escape(sender)
            clean_sub = html.escape(subject)
            clean_date = html.escape(str(date_val)[:25]) if date_val else ""

            lines.append(f"  {is_new}<b>{clean_sender}</b>\n    └ <i>{clean_sub}</i> <tg-spoiler>({clean_date})</tg-spoiler>")

        lines.append("")
        mail.close()
        mail.logout()
    except Exception as e:
        lines.append(f"└ ❌ <i>Ошибка подключения: {html.escape(str(e))}</i>\n")

    return key, lines

def run_standard_html(limit=4):
    accounts = get_accounts()
    out = ["<b>📬 Результаты проверки почтовых ящиков</b>\n"]

    results = {}
    with ThreadPoolExecutor(max_workers=2) as executor:
        futures = [executor.submit(fetch_account_html, k, acc, limit) for k, acc in accounts.items()]
        for f in futures:
            k, lines = f.result()
            results[k] = lines

    # Keep deterministic order: gmail first, then mailru
    for key in ["gmail", "mailru"]:
        if key in results:
            out.extend(results[key])

    out.append("<i>(Обозначения: 🔴 — непрочитанное, ⚪ — прочитанное)</i>")
    print("\n".join(out))

def main():
    args = sys.argv[1:]
    if "--search" in args:
        idx = args.index("--search")
        if idx + 1 >= len(args):
            print("Usage: --search <query> [--days 120] [--limit 20]")
            return
        query = args[idx + 1]
        days = 120
        limit = 20
        if "--days" in args:
            d_idx = args.index("--days")
            if d_idx + 1 < len(args) and args[d_idx + 1].isdigit():
                days = int(args[d_idx + 1])
        if "--limit" in args:
            l_idx = args.index("--limit")
            if l_idx + 1 < len(args) and args[l_idx + 1].isdigit():
                limit = int(args[l_idx + 1])
        run_search(query=query, days=days, limit=limit)
    elif "--deep" in args or "--json" in args:
        limit = 6
        if "--limit" in args:
            idx = args.index("--limit")
            if idx + 1 < len(args) and args[idx+1].isdigit():
                limit = int(args[idx+1])
        run_deep_check(limit=limit)
    elif "--read" in args:
        idx = args.index("--read")
        if idx + 2 < len(args):
            acc = args[idx+1]
            eid = args[idx+2]
            folder = "INBOX"
            if "--folder" in args:
                f_idx = args.index("--folder")
                if f_idx + 1 < len(args):
                    folder = args[f_idx + 1]
            read_full_email(acc, eid, folder=folder)
        else:
            print("Usage: --read <gmail|mailru> <email_id> [--folder INBOX]")
    else:
        run_standard_html(limit=4)

if __name__ == "__main__":
    main()
