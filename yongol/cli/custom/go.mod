module mdman

go 1.23

require (
	github.com/coder/websocket v1.8.15
	github.com/gin-gonic/gin v1.12.0
	github.com/go-fast-docs/go-fast v0.15.0
	github.com/go-fast-docs/go-fast-core v0.15.1
	github.com/go-git/go-billy/v5 v5.9.2
	github.com/go-git/go-git/v5 v5.19.4
	github.com/jackc/pgx/v5 v5.13.0
	github.com/tangine/tangine/go v1.0.2
	github.com/tangine/tangstd/go v1.0.2
	github.com/tongmun/tongmun/go v0.0.1
	github.com/yuin/goldmark v1.8.8
	go.yaml.in/yaml/v3 v3.0.6
	golang.org/x/crypto v0.60.0
	golang.org/x/crypto/x509roots/fallback v0.0.0-20261222204925-9fdfd382df7f
)

replace github.com/tongmun/tongmun/go => ../../../../tongmun/go
