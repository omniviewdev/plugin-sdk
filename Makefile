.PHONY: proto

proto:
	buf generate

# The tree has a backlog of findings, so this reports (and fixes) only the lines this branch changed since
# origin/main, as the Lint workflow does for a pull request. Run `golangci-lint run` to see everything.
lint:
	golangci-lint run --fix --new-from-merge-base=origin/main
