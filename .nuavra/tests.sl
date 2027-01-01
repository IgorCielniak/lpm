# Each push: vet, gofmt, the tests with the race detector, and the build for every target.  (As
# .github/workflows/ci.yml, which GitHub runs on the copy there.)  Go comes from LPM; its caches stay in
# the tools folder of this repository.

import ci.sl

# (the caches of go stay with the tools)
const GO "export GOPATH=/nuavra/tools/go GOCACHE=/nuavra/tools/go-cache; "

[*] -> [* | code:int]
word main
    "arch:go" tools
    "go" GO "go version" str_cat run
    "vet" GO "go vet ./..." str_cat run
    "format" GO "out=$(gofmt -l cmd internal); [ -z \"$out\" ] || { echo \"gofmt would change:\"; echo \"$out\"; gofmt -d cmd internal | head -100; exit 1; }" str_cat run
    "tests" GO "go test -race ./..." str_cat run
    "every target" GO "make cross" str_cat run
    0
end
