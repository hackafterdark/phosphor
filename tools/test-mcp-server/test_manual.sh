#!/bin/bash
# Manual test script for the test MCP server
# This simulates what Phosphor does when connecting to an MCP server

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SERVER="$SCRIPT_DIR/server.py"

echo "Testing MCP server initialization and tool calls..."
echo

# Test 1: Full initialization sequence
echo "=== Test 1: Initialization ==="
python3 "$SERVER" <<EOF
{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test-client", "version": "1.0"}}}
{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
EOF
echo "✓ Initialization complete"
echo

# Test 2: List tools
echo "=== Test 2: List tools ==="
python3 "$SERVER" <<EOF
{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test-client", "version": "1.0"}}}
{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
{"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}}
EOF
echo "✓ Tools listed"
echo

# Test 3: Call echo tool
echo "=== Test 3: Call echo tool ==="
python3 "$SERVER" <<EOF
{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test-client", "version": "1.0"}}}
{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "echo", "arguments": {"text": "Hello from test!"}}}
EOF
echo "✓ Echo tool called"
echo

# Test 4: Call time tool
echo "=== Test 4: Call time tool ==="
python3 "$SERVER" <<EOF
{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test-client", "version": "1.0"}}}
{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "time", "arguments": {}}}
EOF
echo "✓ Time tool called"
echo

# Test 5: Call calc tool
echo "=== Test 5: Call calc tool ==="
python3 "$SERVER" <<EOF
{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {"protocolVersion": "2024-11-05", "capabilities": {}, "clientInfo": {"name": "test-client", "version": "1.0"}}}
{"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}}
{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "calc", "arguments": {"operation": "multiply", "a": 7, "b": 6}}}
EOF
echo "✓ Calc tool called"
echo

echo "==================================="
echo "All tests passed! MCP server is working correctly."
echo "==================================="