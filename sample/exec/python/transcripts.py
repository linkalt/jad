# List transcripts of runs (your own sub-agent runs by default) -> Page(str) with .head/.body/.error/.next/.rows(); pages() follows next; see $JAD_EXECUTABLE transcript list --help
# input: fn.transcripts({path,status,limit,cursor,...}) | fn.transcripts.pages({...}, max_pages=20) yields Pages
import transcript as _t

# The shared code is in transcript.py (the loader puts this folder on sys.path).
Page = _t.Page
TranscriptError = _t.TranscriptError


def transcripts(args=None):
    """List transcripts: one Page. args is a dict of the transcripts keys (None is {})."""
    return _t._call("list", args)


def pages(args=None, max_pages=20):
    """Yield the Page of args, then of each page.next (the complete next request), at most max_pages."""
    return _t._pages("list", args, max_pages)
