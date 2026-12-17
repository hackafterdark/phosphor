#!/usr/bin/env python3
"""
Simple test MCP server for Phosphor integration testing.

Provides basic tools for testing MCP functionality:
- echo: Echo back input text
- time: Get current time
- calc: Simple calculator (add, subtract, multiply, divide)

Usage:
    python3 test-mcp-server.py
    
Or with uvx:
    uvx test-mcp-server.py
"""

import json
import sys
from datetime import datetime
from typing import Any

def echo_tool(params: dict[str, Any]) -> dict[str, Any]:
    """Echo back the input text."""
    text = params.get("text", "")
    return {
        "content": [
            {
                "type": "text",
                "text": f"Echo: {text}"
            }
        ]
    }

def time_tool(params: dict[str, Any]) -> dict[str, Any]:
    """Get current time."""
    now = datetime.now()
    return {
        "content": [
            {
                "type": "text",
                "text": f"Current time: {now.strftime('%Y-%m-%d %H:%M:%S')}"
            }
        ]
    }

def calc_tool(params: dict[str, Any]) -> dict[str, Any]:
    """Simple calculator."""
    operation = params.get("operation", "add")
    a = float(params.get("a", 0))
    b = float(params.get("b", 0))
    
    if operation == "add":
        result = a + b
    elif operation == "subtract":
        result = a - b
    elif operation == "multiply":
        result = a * b
    elif operation == "divide":
        if b == 0:
            result = "Error: division by zero"
        else:
            result = a / b
    else:
        result = f"Unknown operation: {operation}"
    
    return {
        "content": [
            {
                "type": "text",
                "text": f"{a} {operation} {b} = {result}"
            }
        ]
    }

# Tool definitions
TOOLS = [
    {
        "name": "echo",
        "description": "Echo back input text",
        "inputSchema": {
            "type": "object",
            "properties": {
                "text": {
                    "type": "string",
                    "description": "Text to echo"
                }
            },
            "required": ["text"]
        }
    },
    {
        "name": "time",
        "description": "Get current time",
        "inputSchema": {
            "type": "object",
            "properties": {},
            "required": []
        }
    },
    {
        "name": "calc",
        "description": "Simple calculator (add, subtract, multiply, divide)",
        "inputSchema": {
            "type": "object",
            "properties": {
                "operation": {
                    "type": "string",
                    "enum": ["add", "subtract", "multiply", "divide"],
                    "description": "Mathematical operation"
                },
                "a": {
                    "type": "number",
                    "description": "First number"
                },
                "b": {
                    "type": "number",
                    "description": "Second number"
                }
            },
            "required": ["operation", "a", "b"]
        }
    }
]

def handle_request(request: dict[str, Any]) -> dict[str, Any]:
    """Handle an MCP request."""
    method = request.get("method")
    params = request.get("params", {})
    
    # Handle initialization
    if method == "initialize":
        return {
            "jsonrpc": "2.0",
            "id": request.get("id"),
            "result": {
                "protocolVersion": "2024-11-05",
                "capabilities": {
                    "tools": {}
                },
                "serverInfo": {
                    "name": "test-mcp-server",
                    "version": "1.0.0"
                }
            }
        }
    
    # Handle initialized notification (no response needed)
    elif method == "notifications/initialized":
        return {
            "jsonrpc": "2.0",
            "id": request.get("id"),
            "result": {}
        }
    
    elif method == "tools/list":
        return {
            "jsonrpc": "2.0",
            "id": request.get("id"),
            "result": {"tools": TOOLS}
        }
    
    elif method == "tools/call":
        tool_name = params.get("name")
        arguments = params.get("arguments", {})
        
        if tool_name == "echo":
            result = echo_tool(arguments)
        elif tool_name == "time":
            result = time_tool(arguments)
        elif tool_name == "calc":
            result = calc_tool(arguments)
        else:
            result = {
                "content": [
                    {
                        "type": "text",
                        "text": f"Unknown tool: {tool_name}"
                    }
                ]
            }
        
        return {
            "jsonrpc": "2.0",
            "id": request.get("id"),
            "result": result
        }
    
    else:
        return {
            "jsonrpc": "2.0",
            "id": request.get("id"),
            "error": {
                "code": -32601,
                "message": f"Method not found: {method}"
            }
        }

def main():
    """Main loop - read from stdin, write to stdout."""
    print("Test MCP server starting...", file=sys.stderr)
    
    initialized = False
    
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        
        try:
            request = json.loads(line)
            method = request.get("method")
            
            # Handle initialization sequence
            if method == "initialize":
                response = handle_request(request)
                print(json.dumps(response), flush=True)
                continue
            
            if method == "notifications/initialized":
                # Client is ready, we can now handle other requests
                initialized = True
                # Don't send a response for notifications
                continue
            
            # For other methods, we need to be initialized first
            if not initialized:
                # If we get a request before initialization, initialize first
                init_request = {
                    "jsonrpc": "2.0",
                    "id": 0,
                    "method": "initialize",
                    "params": {
                        "protocolVersion": "2024-11-05",
                        "capabilities": {},
                        "clientInfo": {"name": "auto-init", "version": "1.0"}
                    }
                }
                init_response = handle_request(init_request)
                print(json.dumps(init_response), flush=True)
                initialized = True
            
            # Now handle the actual request
            response = handle_request(request)
            print(json.dumps(response), flush=True)
            
        except json.JSONDecodeError as e:
            error_response = {
                "jsonrpc": "2.0",
                "id": None,
                "error": {
                    "code": -32700,
                    "message": f"Parse error: {e}"
                }
            }
            print(json.dumps(error_response), flush=True)
        except Exception as e:
            error_response = {
                "jsonrpc": "2.0",
                "id": None,
                "error": {
                    "code": -32603,
                    "message": f"Internal error: {e}"
                }
            }
            print(json.dumps(error_response), flush=True)

if __name__ == "__main__":
    main()