package provider

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/aws/aws-sdk-go-v2/credentials"
)

// r2Creds is what Cloudflare derives from an API token for R2's S3 API: the
// token's id, and the SHA-256 of the token
// (https://developers.cloudflare.com/r2/api/tokens/).
func r2Creds(ctx context.Context, api cfAPI, account string) (credentials.StaticCredentialsProvider, error) {
	var tok struct{ ID string }
	if err := api.call(ctx, "GET", "/user/tokens/verify", nil, &tok); err != nil {
		if err2 := api.call(ctx, "GET", "/accounts/"+account+"/tokens/verify", nil, &tok); err2 != nil {
			return credentials.StaticCredentialsProvider{}, errors.Join(err, err2)
		}
	}
	sum := sha256.Sum256([]byte(api.token))
	return credentials.NewStaticCredentialsProvider(tok.ID, hex.EncodeToString(sum[:]), ""), nil
}
