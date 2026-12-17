#!/usr/bin/env python3
"""
Integration tests for MCP server functionality.

Tests the server.py to ensure it works correctly.
Can be used in CI or run manually with pytest.
"""

import json
import subprocess
import sys
from pathlib import Path


def run_mcp_request(request: dict, timeout: int = 2) -> dict:
    """Send a request to the MCP server and return the response.

    Uses a proper MCP handshake (initialize -> initialized -> request) so the
    server does not auto-emit an extra init response line.
    """
    server_path = Path(__file__).parent / "server.py"

    init_request = {
        "jsonrpc": "2.0",
        "id": 0,
        "method": "initialize",
        "params": {
            "protocolVersion": "2024-11-05",
            "capabilities": {},
            "clientInfo": {"name": "integration-test", "version": "1.0"},
        },
    }
    init_notif = {
        "jsonrpc": "2.0",
        "method": "notifications/initialized",
        "params": {},
    }

    input_data = "\n".join(
        [json.dumps(init_request), json.dumps(init_notif), json.dumps(request)]
    ) + "\n"

    try:
        result = subprocess.run(
            ["python3", str(server_path)],
            input=input_data,
            capture_output=True,
            text=True,
            timeout=timeout,
        )

        if result.returncode != 0:
            raise Exception(f"Server exited with code {result.returncode}: {result.stderr}")

        # The server emits the initialize response first, then the real response.
        # Parse all non-empty lines and return the last one (the actual response).
        lines = [line for line in result.stdout.strip().split("\n") if line.strip()]
        if not lines:
            raise Exception("No output from server")
        return json.loads(lines[-1])

    except subprocess.TimeoutExpired:
        raise Exception("Request timed out")
    except json.JSONDecodeError as e:
        raise Exception(f"Invalid JSON response: {e}")


def test_list_tools():
    """Test that tools/list returns the expected tools."""
    request = {
        "jsonrpc": "2.0",
        "id": 1,
        "method": "tools/list",
        "params": {}
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 1
    assert "result" in response
    assert "tools" in response["result"]
    
    tools = response["result"]["tools"]
    tool_names = [t["name"] for t in tools]
    
    assert "echo" in tool_names
    assert "time" in tool_names
    assert "calc" in tool_names
    
    print("✓ test_list_tools passed")


def test_echo_tool():
    """Test the echo tool."""
    request = {
        "jsonrpc": "2.0",
        "id": 2,
        "method": "tools/call",
        "params": {
            "name": "echo",
            "arguments": {"text": "hello world"}
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 2
    assert "result" in response
    assert "content" in response["result"]
    
    content = response["result"]["content"]
    assert len(content) == 1
    assert content[0]["type"] == "text"
    assert "hello world" in content[0]["text"]
    
    print("✓ test_echo_tool passed")


def test_time_tool():
    """Test the time tool."""
    request = {
        "jsonrpc": "2.0",
        "id": 3,
        "method": "tools/call",
        "params": {
            "name": "time",
            "arguments": {}
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 3
    assert "result" in response
    assert "content" in response["result"]
    
    content = response["result"]["content"]
    assert len(content) == 1
    assert content[0]["type"] == "text"
    assert "Current time:" in content[0]["text"]
    
    print("✓ test_time_tool passed")


def test_calc_tool_add():
    """Test the calc tool with addition."""
    request = {
        "jsonrpc": "2.0",
        "id": 4,
        "method": "tools/call",
        "params": {
            "name": "calc",
            "arguments": {
                "operation": "add",
                "a": 5,
                "b": 3
            }
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 4
    assert "result" in response
    assert "content" in response["result"]
    
    content = response["result"]["content"]
    assert len(content) == 1
    assert content[0]["type"] == "text"
    assert "8.0" in content[0]["text"]
    
    print("✓ test_calc_tool_add passed")


def test_calc_tool_divide():
    """Test the calc tool with division."""
    request = {
        "jsonrpc": "2.0",
        "id": 5,
        "method": "tools/call",
        "params": {
            "name": "calc",
            "arguments": {
                "operation": "divide",
                "a": 10,
                "b": 2
            }
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 5
    
    content = response["result"]["content"]
    assert "5.0" in content[0]["text"]
    
    print("✓ test_calc_tool_divide passed")


def test_calc_tool_divide_by_zero():
    """Test the calc tool with division by zero."""
    request = {
        "jsonrpc": "2.0",
        "id": 6,
        "method": "tools/call",
        "params": {
            "name": "calc",
            "arguments": {
                "operation": "divide",
                "a": 10,
                "b": 0
            }
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 6
    
    content = response["result"]["content"]
    assert "Error" in content[0]["text"] or "division by zero" in content[0]["text"]
    
    print("✓ test_calc_tool_divide_by_zero passed")


def test_unknown_method():
    """Test that unknown methods return an error."""
    request = {
        "jsonrpc": "2.0",
        "id": 7,
        "method": "unknown/method",
        "params": {}
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 7
    assert "error" in response
    assert response["error"]["code"] == -32601
    
    print("✓ test_unknown_method passed")


def test_unknown_tool():
    """Test that unknown tools return an error."""
    request = {
        "jsonrpc": "2.0",
        "id": 8,
        "method": "tools/call",
        "params": {
            "name": "unknown_tool",
            "arguments": {}
        }
    }
    
    response = run_mcp_request(request)
    
    assert response["jsonrpc"] == "2.0"
    assert response["id"] == 8
    assert "result" in response
    
    content = response["result"]["content"]
    assert "Unknown tool" in content[0]["text"]
    
    print("✓ test_unknown_tool passed")


def run_all_tests():
    """Run all tests."""
    print("Running MCP integration tests...\n")
    
    tests = [
        test_list_tools,
        test_echo_tool,
        test_time_tool,
        test_calc_tool_add,
        test_calc_tool_divide,
        test_calc_tool_divide_by_zero,
        test_unknown_method,
        test_unknown_tool,
    ]
    
    passed = 0
    failed = 0
    
    for test in tests:
        try:
            test()
            passed += 1
        except Exception as e:
            print(f"✗ {test.__name__} failed: {e}")
            failed += 1
    
    print(f"\n{'='*50}")
    print(f"Results: {passed} passed, {failed} failed")
    print(f"{'='*50}")
    
    return failed == 0


if __name__ == "__main__":
    success = run_all_tests()
    sys.exit(0 if success else 1)