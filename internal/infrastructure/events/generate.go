package events

// The Go types of the organization event family are generated from its schema in the contracts
// module at the version that go.mod requires, by buf and protoc-gen-go at pinned versions, and
// committed under gen/. Run go generate ./... with GOWORK=off to regenerate them.
//
//go:generate sh -c "here=\"$DOLLAR(pwd)\" && cd \"$(go list -m -f '{{.Dir}}' github.com/ancyloce/contelys-cloud-contracts)\" && go run github.com/bufbuild/buf/cmd/buf@v1.75.0 generate --template \"${DOLLAR}here/buf.gen.yaml\" -o \"${DOLLAR}here\" --path events/contelys/organization_access/v1/organization.proto"
