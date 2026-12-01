"""OpenAI Python SDK checks against a running gateway (AC-1, AC-2, AC-4, AC-6, AC-36).

Start a gateway in front of the mock backend first (compose profile "core", or
run cmd/mockbackend and cmd/gateway by hand), then:

    GATEWAY_URL=http://127.0.0.1:8080 GATEWAY_API_KEY=sk-demo-123 \
    MOCK_ADMIN_URL=http://127.0.0.1:9101 pytest tests/sdk

Dependencies are pinned in tests/sdk/requirements.txt:

    pip install -r tests/sdk/requirements.txt

MOCK_ADMIN_URL is only needed for the failure-injection test; it is skipped
without it. The tests do not use the network beyond these URLs.
"""

import os

import httpx
import openai
import pytest

BASE_URL = os.environ.get("GATEWAY_URL", "http://127.0.0.1:8080").rstrip("/")
API_KEY = os.environ.get("GATEWAY_API_KEY", "sk-demo-123")
MODEL = os.environ.get("GATEWAY_MODEL", "qwen2.5-0.5b")
MOCK_ADMIN = os.environ.get("MOCK_ADMIN_URL", "")


@pytest.fixture(scope="module")
def client():
    c = openai.OpenAI(base_url=BASE_URL + "/v1", api_key=API_KEY, max_retries=0, timeout=30)
    try:
        c.models.list()
    except Exception as e:  # noqa: BLE001 - any failure means no gateway is running
        pytest.skip(f"gateway not reachable at {BASE_URL}: {e}")
    return c


def test_ac1_non_stream_completion_has_usage(client):
    r = client.chat.completions.create(
        model=MODEL, messages=[{"role": "user", "content": "Xin chào"}]
    )
    assert r.choices[0].message.content
    assert r.usage is not None and r.usage.total_tokens > 0


def test_ac2_stream_completion_ends_cleanly(client):
    stream = client.chat.completions.create(
        model=MODEL,
        messages=[{"role": "user", "content": "Xin chào"}],
        stream=True,
    )
    pieces = [c.choices[0].delta.content for c in stream if c.choices and c.choices[0].delta.content]
    assert len(pieces) > 1


def test_stream_usage_only_when_requested(client):
    stream = client.chat.completions.create(
        model=MODEL,
        messages=[{"role": "user", "content": "hi"}],
        stream=True,
        stream_options={"include_usage": True},
    )
    usages = [c.usage for c in stream if c.usage is not None]
    assert len(usages) == 1 and usages[0].total_tokens > 0


def test_ac36_wrong_key_raises_authentication_error():
    bad = openai.OpenAI(base_url=BASE_URL + "/v1", api_key="sk-wrong", max_retries=0)
    with pytest.raises(openai.AuthenticationError):
        bad.chat.completions.create(model=MODEL, messages=[{"role": "user", "content": "x"}])


def test_unknown_model_is_404(client):
    with pytest.raises(openai.NotFoundError):
        client.chat.completions.create(model="khong-ton-tai", messages=[{"role": "user", "content": "x"}])


def test_invalid_body_is_400_naming_the_field(client):
    with pytest.raises(openai.BadRequestError) as e:
        client.chat.completions.create(model=MODEL, messages=[])
    assert "messages" in str(e.value)


def test_every_response_has_request_id(client):
    raw = client.chat.completions.with_raw_response.create(
        model=MODEL, messages=[{"role": "user", "content": "x"}]
    )
    assert raw.headers.get("x-request-id")


@pytest.mark.skipif(not MOCK_ADMIN, reason="MOCK_ADMIN_URL not set")
def test_ac6_stream_cut_mid_way_raises_api_error(client):
    admin = httpx.Client(base_url=MOCK_ADMIN, timeout=5)
    admin.post("/admin/mode", json={"mode": "drop_after_k", "k": 3}).raise_for_status()
    try:
        with pytest.raises(openai.APIError):
            for _ in client.chat.completions.create(
                model=MODEL, messages=[{"role": "user", "content": "x"}], stream=True
            ):
                pass
    finally:
        admin.post("/admin/mode", json={"mode": "healthy"}).raise_for_status()
