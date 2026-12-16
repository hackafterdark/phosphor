#!/bin/bash
# Quick test script for server.py
# Sends test requests to verify the server works

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SERVER="$SCRIPT_DIR/server.py"

echo "Testing server.py..."
echo

# Test 1: List tools
echo "Test 1: List tools"
echo '{"jsonrpc": "2.0", "id": 1, "method": "tools/list", "params": {}}' | timeout 2 python3 "$SERVER" 2>/dev/null | head -1 | python3 -m json.tool | head -20
echo

# Test 2: Echo tool
echo "Test 2: Echo tool"
echo '{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {"name": "echo", "arguments": {"text": "hello"}}}' | timeout 2 python3 "$SERVER" 2>/dev/null | python3 -m json.tool
echo

# Test 3: Time tool
echo "Test 3: Time tool"
echo '{"jsonrpc": "2.0", "id": 3, "method": "tools/call", "params": {"name": "time", "arguments": {}}}' | timeout 2 python3 "$SERVER" 2>/dev/null | python3 -m json.tool
echo

# Test 4: Calc tool
echo "Test 4: Calc tool (add)"
echo '{"jsonrpc": "2.0", "id": 4, "method": "tools/call", "params": {"name": "calc", "arguments": {"operation": "add", "a": 5, "b": 3}}}' | timeout 2 python3 "$SERVER" 2>/dev/null | python3 -m json.tool
echo

echo "✓ Tests complete"