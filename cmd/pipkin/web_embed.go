package main

import "embed"

//go:embed web.html help.html console.html
var webTemplateFiles embed.FS
