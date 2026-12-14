"""Capture Python pydantic wire samples as golden fixtures for the Go port.

Run once (the source project is read-only):
    E:/Workspace/kama/KamaClaude/.venv/Scripts/python.exe scripts/capture_golden.py

Outputs testdata/golden/{commands,events,envelopes}.jsonl and golden-manifest.json.
The assertions at the bottom lock the three envelope facts that were previously
mis-documented (jsonrpc on responses, string-only request id, data always present).
"""

from __future__ import annotations

import json
import sys
from datetime import date
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
SOURCE_SRC = REPO.parent / "KamaClaude" / "src"
OUT = REPO / "testdata" / "golden"
OUT.mkdir(parents=True, exist_ok=True)
sys.path.insert(0, str(SOURCE_SRC))

import pydantic  # noqa: E402
from kama_claude.core.bus.commands import (  # noqa: E402
    AgentRunCommand,
    AgentRunResult,
    EventSubscribeCommand,
    EventSubscribeResult,
    PermissionRespondCommand,
    PermissionRespondResult,
    PingCommand,
    PongResult,
    SessionCloseCommand,
    SessionCloseResult,
    SessionCompactCommand,
    SessionCompactResult,
    SessionCreateCommand,
    SessionCreateResult,
    SessionGetHistoryCommand,
    SessionGetHistoryResult,
    SessionSendMessageCommand,
    SessionSendMessageResult,
)
from kama_claude.core.bus.envelope import (  # noqa: E402
    EventPushEnvelope,
    JsonRpcError,
    JsonRpcRequest,
    JsonRpcSuccess,
    make_error,
)
from kama_claude.core.bus.events import (  # noqa: E402
    ContextCompactedEvent,
    CoreStartedEvent,
    LlmModelSelectedEvent,
    LlmTokenEvent,
    LlmUsageEvent,
    LogLineEvent,
    PermissionDeniedEvent,
    PermissionGrantedEvent,
    PermissionRequestedEvent,
    RunFinishedEvent,
    RunStartedEvent,
    SessionClosedEvent,
    SessionCreatedEvent,
    SessionMessageReceivedEvent,
    SessionResumedEvent,
    SessionWaitingForInputEvent,
    SkillInvokedEvent,
    StepFinishedEvent,
    StepStartedEvent,
    SubagentFinishedEvent,
    SubagentStartedEvent,
    ToolCallFailedEvent,
    ToolCallFinishedEvent,
    ToolCallStartedEvent,
)

TS = "2026-01-01T00:00:00.000000+00:00"
RUN = "20260101-000000-abc123"
SID = "sess-000000000000"


def dump_lines(path: Path, models: list) -> None:
    """Write one model_dump_json() result per line, preserving pydantic field order."""
    lines = [m.model_dump_json() for m in models]
    path.write_text("\n".join(lines) + "\n", encoding="utf-8")


commands = [
    PingCommand(client="cli/0.0.1"),
    PongResult(server_version="0.0.1", uptime_ms=1234, received_at=TS),
    AgentRunCommand(goal="do the thing"),
    AgentRunResult(run_id=RUN),
    EventSubscribeCommand(topics=["step.*", "tool.*"]),
    EventSubscribeResult(subscription_id="sub-deadbeef"),
    SessionCreateCommand(),
    SessionCreateResult(session_id=SID, status="active"),
    SessionSendMessageCommand(session_id=SID, content="hello"),
    SessionSendMessageResult(run_id=RUN),
    SessionGetHistoryCommand(session_id=SID),
    SessionGetHistoryResult(messages=[{"role": "user", "content": "hello"}]),
    SessionCloseCommand(session_id=SID),
    SessionCloseResult(status="closed"),
    PermissionRespondCommand(tool_use_id="toolu_01", decision="allow_once"),
    PermissionRespondResult(),
    SessionCompactCommand(session_id=SID),
    SessionCompactResult(summary_tokens=100, saved_tokens=50),
]

events = [
    CoreStartedEvent(listen_addr="127.0.0.1:7437", version="0.0.1"),
    RunStartedEvent(run_id=RUN, goal="do the thing", ts=TS),
    RunFinishedEvent(run_id=RUN, status="success", steps=3, ts=TS),
    StepStartedEvent(run_id=RUN, step=1, ts=TS),
    StepFinishedEvent(run_id=RUN, step=1, ts=TS),
    ToolCallStartedEvent(run_id=RUN, tool_use_id="toolu_01", tool_name="bash", params={"command": "echo hi"}, ts=TS),
    ToolCallFinishedEvent(run_id=RUN, tool_use_id="toolu_01", tool_name="bash", elapsed_ms=12, output="hi", ts=TS),
    ToolCallFailedEvent(run_id=RUN, tool_use_id="toolu_02", tool_name="bash", error_class="runtime_error", error_message="boom", elapsed_ms=5, ts=TS),
    LlmTokenEvent(run_id=RUN, token="你好", ts=TS),
    LlmUsageEvent(run_id=RUN, input_tokens=10, output_tokens=5, cache_read_input_tokens=2, cache_creation_input_tokens=3, context_pct=0.25, ts=TS),
    LlmModelSelectedEvent(run_id=RUN, model="claude-sonnet-4-6", strategy="static", ts=TS),
    LogLineEvent(run_id=RUN, level="INFO", source="kama.core", message="line", ts=TS),
    SessionCreatedEvent(session_id=SID, mode="chat", ts=TS),
    SessionMessageReceivedEvent(session_id=SID, content="hello", ts=TS),
    SessionWaitingForInputEvent(session_id=SID, last_run_id=RUN, ts=TS),
    SessionResumedEvent(session_id=SID, ts=TS),
    SessionClosedEvent(session_id=SID, ts=TS),
    ContextCompactedEvent(session_id=SID, run_id=RUN, original_tokens=100, summary_tokens=40, ts=TS),
    PermissionRequestedEvent(run_id=RUN, tool_use_id="toolu_01", tool_name="bash", params={"command": "echo hi"}, param_preview="command='echo hi'", session_id=SID, ts=TS),
    PermissionGrantedEvent(run_id=RUN, tool_use_id="toolu_01", decision="allow_once", ts=TS),
    PermissionDeniedEvent(run_id=RUN, tool_use_id="toolu_02", decision="deny_once", ts=TS),
    SubagentStartedEvent(run_id=RUN, parent_run_id=RUN, description="sub agent", ts=TS),
    SubagentFinishedEvent(run_id=RUN, parent_run_id=RUN, status="success", ts=TS),
    SkillInvokedEvent(skill_name="review", arguments="file.go", run_id=RUN, ts=TS),
]

envelopes = [
    JsonRpcRequest(id="cli-1", method="core.ping", params={"client": "cli/0.0.1"}),
    JsonRpcSuccess(id="cli-1", result={"pong": True}),
    JsonRpcError(id="cli-1", error=make_error("cli-1", -32700, "Parse error").error),
    make_error(None, -32600, "Invalid Request", "detail"),
    EventPushEnvelope(event=CoreStartedEvent(listen_addr="127.0.0.1:7437", version="0.0.1").model_dump()),
]

dump_lines(OUT / "commands.jsonl", commands)
dump_lines(OUT / "events.jsonl", events)
dump_lines(OUT / "envelopes.jsonl", envelopes)

manifest = {
    "captured_on": date.today().isoformat(),
    "pydantic_version": pydantic.__version__,
    "source": "../KamaClaude/src/kama_claude/core/bus",
    "counts": {
        "commands": len(commands),
        "events": len(events),
        "envelopes": len(envelopes),
    },
    "source_baseline": {"py_files": 85, "py_lines": 7228, "test_functions": 268},
}
(OUT / "golden-manifest.json").write_text(
    json.dumps(manifest, ensure_ascii=False, indent=2) + "\n", encoding="utf-8"
)

# Lock the three facts that used to be wrong in docs/golang-migration-plan.md 4.1.
success = json.loads(envelopes[1].model_dump_json())
error = json.loads(envelopes[2].model_dump_json())
request = json.loads(envelopes[0].model_dump_json())
assert success["jsonrpc"] == "2.0", "response must include jsonrpc"
assert error["jsonrpc"] == "2.0", "error must include jsonrpc"
assert "data" in error["error"] and error["error"]["data"] is None, "data always present"
assert isinstance(request["id"], str), "request id must be a string"
assert list(success) == ["jsonrpc", "id", "result"], "success field order"
assert list(error) == ["jsonrpc", "id", "error"], "error field order"
print(f"golden captured: {manifest['counts']}")
