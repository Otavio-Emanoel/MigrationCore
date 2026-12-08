module github.com/migrationcore/migrationcore/workers

go 1.26.11

require (
	github.com/migrationcore/migrationcore/shared v0.0.0
	gopkg.in/yaml.v3 v3.0.1
)

replace github.com/migrationcore/migrationcore/shared => ../shared
