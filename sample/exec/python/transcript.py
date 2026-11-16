# Read a transcript through the jad CLI; returns Page(str) with .head/.body/.error/.next/.rows(); pages() follows next; see $JAD_EXECUTABLE transcript read --help
# input: fn.transcript({path,turns,source,role,tool,search,context,step,part,cursor}) | fn.transcript.pages({...}, max_pages=20) yields Pages
import json as _json
import os as _os
import re as _re
import subprocess as _subprocess

# Python >= 3.8, standard library only. The Page and the two public functions are this file's
# API; transcripts.py imports this module for the shared code (the underscore names).

_STDERR_TAIL = 2000
_STEP_LINE = _re.compile(r"^([0-9]+\.[0-9]+) (.*)$", _re.DOTALL)
_CALL_ARGS = _re.compile(r"^call (.+?) (ok|error|no-result)(?: ([0-9]+)B)? (\{.*)$", _re.DOTALL)
_CALL_ANY = _re.compile(r"^call (.+?) (ok|error|no-result)(?: ([0-9]+)B)?(?: (.*))?$", _re.DOTALL)
_RESULT = _re.compile(r"^result \[(.*)\] (ok|error) ([0-9]+)B without its call$", _re.DOTALL)
_MESSAGE = _re.compile(r"^([^\s:]+):(?: (.*))?$", _re.DOTALL)


class TranscriptError(Exception):
    """The CLI answered with an error head; .page is the Page and .head its head."""

    def __init__(self, message, page=None, head=None):
        Exception.__init__(self, message)
        self.page = page
        self.head = head


class Page(str):
    """The CLI's stdout, unchanged: line 1 is the JSON head, the rest is the body."""

    def __new__(cls, text, kind=None):
        page = str.__new__(cls, text)
        page._kind = kind  # "read" (a transcript), "list" (runs) or None (told by the body)
        page._cache = {}
        return page

    @property
    def head(self):
        if "head" not in self._cache:
            head = _head_of(str(self))
            if head is None:
                raise ValueError("line 1 is not a JSON object")
            self._cache["head"] = head
        return self._cache["head"]

    @property
    def body(self):
        return str(self).partition("\n")[2]

    @property
    def error(self):
        error = self.head.get("error")
        return error if isinstance(error, str) else None

    @property
    def next(self):
        following = self.head.get("next")
        return following if isinstance(following, dict) else None

    def lines(self):
        lines = self.body.split("\n")
        if lines and lines[-1] == "":
            lines.pop()
        return lines

    def rows(self):
        head = self.head
        if self.error is not None:
            message = self.error + (": " + head["msg"] if isinstance(head.get("msg"), str) and head["msg"] else "")
            raise TranscriptError(message, self, head)
        lines = self.lines()
        kind = self._kind
        if kind is None:
            kind = "read" if lines and _STEP_LINE.match(lines[0]) else "list"
        if kind == "read":
            if "span" in head or (lines and lines[0].startswith("== ")):
                raise ValueError("a step read in detail is text, not rows: use .body")
            return [_step_row(line) for line in lines]
        return [_run_row(line) for line in lines]


def _head_of(text):
    try:
        head = _json.loads(text.split("\n", 1)[0])
    except ValueError:
        return None
    return head if isinstance(head, dict) else None


def _step_row(line):
    found = _STEP_LINE.match(line)
    if found is None:
        return {"id": None, "kind": "unknown", "rest": line}
    step, rest = found.groups()
    if rest.startswith("call "):
        parsed = _CALL_ARGS.match(rest) or _CALL_ANY.match(rest)
        if parsed is None:
            return {"id": step, "kind": "call", "rest": rest[len("call "):]}
        tool, status, size, args = parsed.groups()
        return {"id": step, "kind": "call", "tool": tool, "status": status, "bytes": int(size) if size is not None else None, "args": args or ""}
    if rest.startswith("result ["):
        parsed = _RESULT.match(rest)
        if parsed is None:
            return {"id": step, "kind": "result", "rest": rest[len("result "):]}
        call_id, status, size = parsed.groups()
        return {"id": step, "kind": "result", "call_id": call_id, "status": status, "bytes": int(size)}
    if rest.startswith("["):
        return {"id": step, "kind": "marker", "text": rest}
    parsed = _MESSAGE.match(rest)
    if parsed is None:
        return {"id": step, "kind": "unknown", "rest": rest}
    role, preview = parsed.groups()
    return {"id": step, "kind": role, "preview": preview or ""}


def _run_row(line):
    fields = line.split(" ", 5)
    if len(fields) < 6:
        return {"path": fields[0], "rest": " ".join(fields[1:])}
    path, status, size, active, call, agent = fields
    size_bytes = int(size[:-1]) if size.endswith("B") and _re.fullmatch(r"[0-9]+", size[:-1]) else None
    return {"path": path, "status": status, "size": size, "bytes": size_bytes, "active": active, "call": None if call == "-" else call, "agent": agent}


def _check_args(args):
    if args is None:
        return {}
    if not isinstance(args, dict):
        raise TypeError("the arguments are a dict (or None), not " + type(args).__name__)
    return args


def _call(sub, args):
    # Runs "jad transcript <sub>" with the JSON on stdin (never in argv, never through a shell).
    args = _check_args(args)
    use = "extension.transcript" if sub == "read" else "extension.transcripts"
    exe = _os.environ.get("JAD_EXECUTABLE", "")
    if not exe or not _os.path.isfile(exe) or not _os.access(exe, _os.X_OK):
        raise RuntimeError("context_unavailable: JAD_EXECUTABLE is not visible in this exec run (not configured or hidden by the sandbox); use " + use)
    label = "jad transcript " + sub
    try:
        done = _subprocess.run([exe, "transcript", sub], input=_json.dumps(args).encode("utf-8"), stdout=_subprocess.PIPE, stderr=_subprocess.PIPE)
    except OSError as error:
        raise RuntimeError(label + " could not be started: " + str(error))
    text = done.stdout.decode("utf-8", errors="replace")
    head = _head_of(text)
    code = done.returncode
    if head is not None and (code == 0 or (code in (1, 2) and isinstance(head.get("error"), str))):
        return Page(text, sub)
    tail = done.stderr[-_STDERR_TAIL:].decode("utf-8", errors="replace")
    reason = "line 1 of stdout is not a JSON head" if head is None else "no error head"
    raise RuntimeError(label + " failed (exit " + str(code) + "; " + reason + "); stderr: " + tail)


def _pages(sub, args, max_pages):
    if max_pages < 1:
        raise ValueError("max_pages must be at least 1")
    args = _check_args(args)

    def generate():
        request = args
        for _ in range(max_pages):
            page = _call(sub, request)
            yield page
            request = page.next
            if page.error is not None or request is None:
                return

    return generate()


def transcript(args=None):
    """Read a transcript: one Page. args is a dict of the transcript keys (None is {})."""
    return _call("read", args)


def pages(args=None, max_pages=20):
    """Yield the Page of args, then of each page.next (the complete next request), at most max_pages."""
    return _pages("read", args, max_pages)
