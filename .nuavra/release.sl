# A version tag (v*): the tests, the build for every target, SHA256SUMS and its signature with the secret
# LPM_SIGNING_KEY (the release key's PEM), and install.sh.  They are handed over: a release of the tag takes
# them from this check.  (As .github/workflows/release.yml.)

import ci.sl

# (the caches of go stay with the tools)
const GO "export GOPATH=/nuavra/tools/go GOCACHE=/nuavra/tools/go-cache; "

[*] -> [* | code:int]
word main
    tag "v" starts_with? not if "only version tags (v*)" skip end
    "arch:go" tools
    "tests" GO "go test ./..." str_cat run
    "build" GO "make cross VERSION=\"$NUAVRA_TAG\"" str_cat run
    "checksums and signature" "
        test -n \"$LPM_SIGNING_KEY\" || { echo 'the secret LPM_SIGNING_KEY (the release key PEM) is missing'; exit 1; }
        umask 077; printf '%s\\n' \"$LPM_SIGNING_KEY\" > /tmp/key.pem
        cd dist && sha256sum lpm-* getod-* > SHA256SUMS
        openssl pkeyutl -sign -inkey /tmp/key.pem -rawin -in SHA256SUMS -out SHA256SUMS.sig; s=$?
        rm -f /tmp/key.pem; [ $s = 0 ] || exit $s
        cp ../install.sh .
    " run
    "dist" keep
    0
end
