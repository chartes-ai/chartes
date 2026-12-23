package ui

import _ "embed"

//go:embed index.html
var IndexHTML []byte

//go:embed mcp_app.html
var MCPAppHTML []byte

//go:embed SKILL.md
var SkillMD []byte
