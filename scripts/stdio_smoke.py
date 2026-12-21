#!/usr/bin/env python3
"""Exercise actual stdio JSON-RPC without credentials or upstream calls."""
import json
import os
import subprocess
import sys


def main():
    requests = [
        {"id": 1, "method": "initialize", "params": {
            "protocolVersion": "2025-11-25", "capabilities": {},
            "clientInfo": {"name": "stdio-smoke", "version": "1"},
        }},
        {"method": "notifications/initialized"},
        {"id": 2, "method": "tools/list"},
        {"id": 3, "method": "tools/call", "params": {"name": "list_dives", "arguments": {}}},
        {"id": 4, "method": "tools/call", "params": {"name": "get_dive", "arguments": {"id": 1, "unexpected": True}}},
    ]
    env = {k: v for k, v in os.environ.items() if not k.startswith("DIVESSI_")}
    with subprocess.Popen([sys.argv[1]], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True, env=env) as proc:
        stdin, stdout = proc.stdin, proc.stdout
        assert stdin is not None and stdout is not None

        def send(request):
            stdin.write(json.dumps({"jsonrpc": "2.0", **request}) + "\n")
            stdin.flush()

        def receive(expected):
            while True:
                line = stdout.readline()
                if not line:
                    raise AssertionError("MCP process exited before responding")
                msg = json.loads(line)
                if msg.get("id") == expected:
                    return msg

        # Keep the child alive until all requests have been answered; closing
        # stdin earlier can cancel outstanding work on a conforming server.
        try:
            import signal
            def timeout(_signum, _frame):
                raise TimeoutError("stdio smoke timed out")
            signal.signal(signal.SIGALRM, timeout)
            signal.alarm(15)
            send(requests[0])
            assert receive(1)["result"]["serverInfo"]["name"] == "divessi-mcp"
            send(requests[1])
            send(requests[2])
            tools = receive(2)["result"]["tools"]
            assert {t["name"] for t in tools} == {"list_dives", "get_dive", "create_dive", "edit_dive", "remove_dive"}
            assert {t["name"] for t in tools if t["annotations"].get("readOnlyHint")} == {"list_dives", "get_dive"}
            send(requests[3])
            missing = receive(3)["result"]
            assert missing["isError"] and "DIVESSI_TOKEN" in missing["content"][0]["text"]
            send(requests[4])
            bad = receive(4)
            send({"id": 5, "method": "tools/call", "params": {"name": "remove_dive", "arguments": {"id": 1}}})
            blocked = receive(5)["result"]
            assert blocked["isError"] and "writes disabled" in blocked["content"][0]["text"]
            assert "unexpected" in json.dumps(bad), bad
            assert "error" in bad or bad.get("result", {}).get("isError"), bad
            _, stderr = proc.communicate(timeout=5)
            assert proc.returncode == 0 and not stderr.strip(), stderr
        finally:
            signal.alarm(0)
            if proc.poll() is None:
                proc.kill()
    print("stdio verified: initialize, tool discovery, missing credentials, invalid arguments, clean exit")


if __name__ == "__main__":
    main()
