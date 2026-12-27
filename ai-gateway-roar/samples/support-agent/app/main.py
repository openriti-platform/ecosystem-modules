"""Minimal support-triage agent. Knows nothing about Roar: the
roar-ai-gateway trait injects OPENAI_BASE_URL, OPENAI_API_KEY and LLM_MODEL."""
import json
import logging
import os

from fastapi import FastAPI, Request
from fastapi.responses import JSONResponse
from openai import APIConnectionError, APIStatusError, OpenAI
from pydantic import BaseModel

client = OpenAI()  # reads OPENAI_BASE_URL + OPENAI_API_KEY
MODEL = os.environ.get("LLM_MODEL", "llama-3.3-70b")
app = FastAPI()
log = logging.getLogger("uvicorn.error")

# Gateway statuses the caller can act on: 402 (spend cap reached or out of
# credits) and 429 (rate limited). Anything else, such as a bad key or a wrong
# region, is this service's problem, so callers see a 502.
PASS_THROUGH = {402, 429}

TOOLS = [{
    "type": "function",
    "function": {
        "name": "route_ticket",
        "description": "Route a support ticket to a team with a priority.",
        "parameters": {
            "type": "object",
            "properties": {
                "team": {"type": "string", "enum": ["billing", "platform", "security", "other"]},
                "priority": {"type": "string", "enum": ["p1", "p2", "p3"]},
                "summary": {"type": "string"},
            },
            "required": ["team", "priority", "summary"],
        },
    },
}]


class Ticket(BaseModel):
    text: str


def error_response(status, code, message, headers=None):
    return JSONResponse({"error": {"code": code, "message": message}}, status, headers)


@app.exception_handler(APIStatusError)
def gateway_error(_: Request, exc: APIStatusError):
    log.error("gateway error: status=%s code=%s request_id=%s message=%s", exc.status_code,
              exc.code, exc.response.headers.get("x-roar-request-id"), exc.message)
    if exc.status_code not in PASS_THROUGH:
        return error_response(502, "llm_gateway_error", "The LLM gateway rejected the request.")
    retry_after = exc.response.headers.get("retry-after")
    return error_response(
        exc.status_code,
        exc.code or "llm_gateway_error",
        "The LLM rate limit was reached. Try again later." if exc.status_code == 429
        else "The LLM budget or credit for this environment is used up.",
        {"retry-after": retry_after} if retry_after else None,
    )


@app.exception_handler(APIConnectionError)  # includes timeouts
def gateway_unreachable(_: Request, exc: APIConnectionError):
    log.error("gateway unreachable: %s", exc)
    return error_response(502, "llm_gateway_unreachable", "Could not reach the LLM gateway.")


@app.get("/healthz")
def healthz():
    return {"ok": True, "model": MODEL}


@app.post("/triage")
def triage(ticket: Ticket):
    resp = client.chat.completions.create(
        model=MODEL,
        messages=[
            {"role": "system", "content": "You triage support tickets. Always call route_ticket."},
            {"role": "user", "content": ticket.text},
        ],
        tools=TOOLS,
        # Not every model accepts a forced tool call (Claude Sonnet refuses it),
        # so let the model choose and handle the case where it does not call.
        tool_choice="auto",
    )
    calls = resp.choices[0].message.tool_calls
    if not calls:
        return error_response(502, "no_tool_call", "The model did not route the ticket. Try again.")
    # Roar returns x-roar-request-id; handy to log for cost/debug correlation.
    return {"decision": json.loads(calls[0].function.arguments), "model": resp.model}
