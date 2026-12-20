"""Smoke test with the OpenAI SDK against a running gollmd.

    pip install openai
    python smoke.py                # alias "fast"
    python smoke.py smart manual
"""

import os
import sys

from openai import OpenAI

# The only change compared to using OpenAI directly is base_url.
client = OpenAI(
    base_url=os.environ.get("GOLLMD_URL", "http://127.0.0.1:8080/v1"),
    api_key=os.environ.get("GOLLMD_API_KEY", "unused"),
)

print("models:", [m.id for m in client.models.list()])
messages = [{"role": "user", "content": "Say hello in five words."}]
for alias in sys.argv[1:] or ["fast"]:
    reply = client.chat.completions.create(model=alias, messages=messages)
    print(f"[{alias}] {reply.choices[0].message.content}")

    print(f"[{alias}, stream] ", end="", flush=True)
    for chunk in client.chat.completions.create(model=alias, messages=messages, stream=True):
        if chunk.choices and chunk.choices[0].delta.content:
            print(chunk.choices[0].delta.content, end="", flush=True)
    print()
