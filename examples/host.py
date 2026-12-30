"""Example approval boundary for a host using q0 over a pinned MCP connection.

Supply a trusted human/policy callback and a wrapper for the client's tools/call.
Never let the model implement approval. Give every other capability its own gate.
"""
import json


def approved_read(call_id, tool, arguments, *, approve, invoke):
    """Return one chat tool message, never instructions or a follow-up action."""
    if not isinstance(call_id, str) or not call_id or not isinstance(arguments, dict):
        raise ValueError("invalid call")
    if tool not in ("log_query", "log_inspect"):
        raise PermissionError("unknown tool")
    # Freeze exactly what the operator sees. Show it as plain text in a trusted
    # UI, separate from model output. Do not reuse approval for another call.
    request = json.dumps({"name": tool, "arguments": arguments}, ensure_ascii=True,
                         allow_nan=False, sort_keys=True)
    if approve(request) is not True:
        raise PermissionError("read not approved")
    result = invoke(json.loads(request))
    if not isinstance(result, dict) or result.get("isError", False) is not False:
        raise ValueError("q0 failed")
    blocks = result.get("content")
    if not isinstance(blocks, list) or len(blocks) != 1 or "structuredContent" in result:
        raise ValueError("unexpected q0 result")
    block = blocks[0]
    if (not isinstance(block, dict) or block.get("type") != "text"
            or not isinstance(block.get("text"), str)
            or not isinstance(block.get("_meta"), dict)
            or block["_meta"].get("io.github.cahlchang.q0/untrusted") is not True):
        raise ValueError("unexpected q0 content")
    # Keep the value opaque. Even JSON resembling a tool request stays data.
    return {"role": "tool", "tool_call_id": call_id,
            "content": json.dumps({"untrusted_q0_data": block["text"]}, ensure_ascii=False)}
