#!/usr/bin/env python3
"""Plan or resume the authenticated Work migration; never edits storage directly."""
import argparse
import json
import os
import sys
import urllib.error
import urllib.parse
import urllib.request


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base-url", required=True)
    parser.add_argument("--space", required=True)
    parser.add_argument("--project", required=True)
    parser.add_argument("--apply", action="store_true")
    parser.add_argument("--expected-digest")
    args = parser.parse_args()
    origin = urllib.parse.urlsplit(args.base_url)
    if origin.username or origin.password or origin.query or origin.fragment:
        parser.error("base URL must not contain credentials, query or fragment")
    if origin.scheme != "https" and not (
        origin.scheme == "http" and origin.hostname in ("127.0.0.1", "localhost", "::1")
    ):
        parser.error("HTTPS is required except for a loopback development service")
    if args.apply and not args.expected_digest:
        parser.error("--apply requires the reviewed --expected-digest")
    token = os.environ.get("DATATUG_BEARER_TOKEN")
    if not token:
        parser.error("set DATATUG_BEARER_TOKEN in the environment")
    base = args.base_url.rstrip("/") + "/v0/datatug/work/migration"
    # Never follow a redirect carrying an Authorization header to another host.
    class NoRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, *_args, **_kwargs):
            return None
    opener = urllib.request.build_opener(NoRedirect())

    def request(url, data=None):
        encoded = None if data is None else json.dumps(data).encode("utf-8")
        req = urllib.request.Request(url, data=encoded, headers={
            "Authorization": "Bearer " + token,
            "Content-Type": "application/json",
            "Accept": "application/json",
        })
        try:
            with opener.open(req, timeout=120) as response:
                raw = response.read(5 * 1024 * 1024 + 1)
        except urllib.error.HTTPError as exc:
            raise RuntimeError("migration request failed with HTTP " + str(exc.code)) from None
        if len(raw) > 5 * 1024 * 1024:
            raise RuntimeError("migration report exceeds the client limit")
        return json.loads(raw)

    scope = {"spaceID": args.space, "projectID": args.project}
    report = request(base + "/plan?" + urllib.parse.urlencode(scope))
    print(json.dumps(report, indent=2), flush=True)
    if not args.apply:
        return
    if report.get("digest") != args.expected_digest:
        raise RuntimeError("current source digest differs from the reviewed plan; no writes sent")
    previous = report.get("imported", 0)
    for _ in range(1000):
        if report.get("state") == "ready":
            return
        report = request(base, dict(scope, digest=args.expected_digest))
        print(json.dumps({key: value for key, value in report.items() if key != "entries"}), flush=True)
        if report.get("state") == "ready":
            return
        current = report.get("imported", 0)
        if current <= previous:
            raise RuntimeError("migration made no progress; inspect the service before retrying")
        previous = current
    raise RuntimeError("migration exceeded the bounded retry count")


if __name__ == "__main__":
    try:
        main()
    except (RuntimeError, urllib.error.URLError, ValueError) as exc:
        print(str(exc), file=sys.stderr)
        sys.exit(1)
