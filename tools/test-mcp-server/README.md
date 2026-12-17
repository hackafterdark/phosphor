# Test MCP Server

Simple test MCP server for Phosphor integration testing.

## Files

- `server.py` - The MCP server (Python, no dependencies)
- `integration_test.py` - Integration tests (8 tests)
- `run_quick.sh` - Quick manual test
- `test_init.sh` - Test initialization handshake
- `test_manual.sh` - Full manual test suite
- `config-example.json` - Example config snippet

## Quick Test

```bash
# Test basic functionality
./run_quick.sh

# Test initialization handshake
./test_init.sh

# Run full manual suite
./test_manual.sh

# Run integration tests
python3 integration_test.py
```

## Add to Phosphor

Add to `.phosphor/phosphor.json` (path is relative to the workspace root):

```json
"mcp": {
  "test": {
    "type": "stdio",
    "command": "python3",
    "args": ["tools/test-mcp-server/server.py"],
    "timeout": 5
  }
}
```

## Tools Provided

1. **echo** - Echo back input text
2. **time** - Get current time
3. **calc** - Simple calculator (add, subtract, multiply, divide)

## Use Cases

- Manual testing of MCP management dialog
- Integration tests in CI
- Testing MCP client implementations
- Demo/example MCP server

## Notes

- No external dependencies (just Python stdlib)
- Fast (no network calls)
- Handles full MCP initialization handshake
- Useful for testing both manual and automated scenarios