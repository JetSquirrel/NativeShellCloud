package files

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
)

// At opens the store the entry function is given in NSHC_FILES:
// "dir:<path>" or "s3:<region>/<bucket>".
func At(ctx context.Context, place string) (Store, error) {
	kind, rest, _ := strings.Cut(place, ":")
	switch kind {
	case "dir":
		return NewDir(rest)
	case "s3":
		region, bucket, ok := strings.Cut(rest, "/")
		if !ok || region == "" || bucket == "" {
			break
		}
		cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
		if err != nil {
			return nil, err
		}
		return AmazonS3(region, bucket, cfg.Credentials), nil
	}
	return nil, fmt.Errorf("%q names no place for files (dir:<path> or s3:<region>/<bucket>)", place)
}
