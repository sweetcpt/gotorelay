package ops

import _ "embed"

// Dashboard assets are kept as normal source files for reviewability and are
// embedded into the Go binary. Deployment remains a single binary with no Node
// or external static-file runtime dependency.
//
//go:embed web/dashboard.css
var dashboardCSS string

//go:embed web/dashboard.js
var dashboardJS string

const dashboardHTMLBeforeCSS = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="color-scheme" content="light">
<link rel="icon" href="data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 32 32'%3E%3Crect width='32' height='32' rx='8' fill='%231F40ED'/%3E%3Ctext x='16' y='22' font-size='17' font-weight='700' font-family='Georgia' fill='%23FFFFFF' text-anchor='middle'%3EG%3C/text%3E%3C/svg%3E">
<title>GotoRelay</title>
<style>
`

const dashboardHTMLAfterCSS = `
</style>
</head>
<body>
<div id="app"></div>
<script>const opsCsrf=`

const dashboardHTMLTail = `
</script>
</body>
</html>`

var dashboardPageStart = dashboardHTMLBeforeCSS + dashboardCSS + dashboardHTMLAfterCSS
var dashboardPageEnd = ";\n" + dashboardJS + dashboardHTMLTail
