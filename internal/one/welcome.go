package one

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"html/template"
	"io"
	texttemplate "text/template"
)

// New machines start with a working route while leaving common app ports free.
const welcomePort = 18080

//go:embed guest/welcome.html
var welcomeHTML string

//go:embed guest/cloud-config.yaml
var cloudConfigYAML string

var welcomePage = template.Must(template.New("welcome").Parse(welcomeHTML))
var guestConfig = texttemplate.Must(texttemplate.New("cloud-config").Parse(cloudConfigYAML))

func renderWelcome(w io.Writer, v VM, demo bool) error {
	return welcomePage.Execute(w, struct {
		VM
		Demo bool
	}{v, demo})
}

func guestUserData(v VM) (string, error) {
	var page, config bytes.Buffer
	if err := renderWelcome(&page, v, false); err != nil {
		return "", err
	}
	err := guestConfig.Execute(&config, struct {
		Page string
		Port int
	}{base64.StdEncoding.EncodeToString(page.Bytes()), welcomePort})
	return config.String(), err
}
