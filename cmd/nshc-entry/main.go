// Command nshc-entry is the AWS entry function: internal/entry behind a
// Lambda function URL. Configuration comes from the environment:
//
//	NSHC_MODEL         the app model (generated/model.json), as JSON
//	NSHC_DATABASE_URL  PostgreSQL DSN of the target, with the nshc_entry role
//	NSHC_DYNAMO_TABLE  instead of a DSN: the DynamoDB table of the target, in
//	                   the function's own region and reached with its role
//	NSHC_MAIL_FROM     sender of sign-in codes: through SES (NSHC_MAIL_REGION), or
//	                   through the mail server of NSHC_SMTP_URL when that is set
//	NSHC_CLIENT_IP_HEADER  header in which a proxy in front of the entry names the
//	                   caller, such as CloudFront-Viewer-Address; without one the
//	                   limits on codes count by the address that connected
//	NSHC_SITE_DIR      directory of the app's site, if it has one
//
// Outside Lambda (no AWS_LAMBDA_RUNTIME_API) it is an HTTP server on
// NSHC_ADDR: that is how it runs in a container, and in tests.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"nshc/internal/backend"
	"nshc/internal/entry"
	"nshc/internal/files"
	"nshc/internal/model"
)

func main() {
	ctx := context.Background()
	var app model.App
	if err := json.Unmarshal([]byte(os.Getenv("NSHC_MODEL")), &app); err != nil || app.Auth == "" {
		log.Fatalf("NSHC_MODEL: not a model (%v)", err)
	}
	var b backend.Backend
	var err error
	if table := os.Getenv("NSHC_DYNAMO_TABLE"); table != "" {
		b, err = backend.OpenDynamo(ctx, &app, backend.DynamoConfig{Table: table, Endpoint: os.Getenv("NSHC_DDB_ENDPOINT")})
	} else {
		b, err = backend.OpenPG(ctx, &app, os.Getenv("NSHC_DATABASE_URL"))
	}
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	o := entry.Options{StartFloor: entry.DefaultStartFloor, Origins: app.Origins, Storages: app.Storages(), ClientIPHeader: os.Getenv("NSHC_CLIENT_IP_HEADER")}
	if from := os.Getenv("NSHC_MAIL_FROM"); from != "" {
		if smtpURL := os.Getenv("NSHC_SMTP_URL"); smtpURL != "" {
			o.Mail, err = entry.SMTPMailer(smtpURL, from, os.Getenv("NSHC_APP_NAME"))
		} else {
			o.Mail, err = sesMailer(ctx, from, os.Getenv("NSHC_MAIL_REGION"), os.Getenv("NSHC_APP_NAME"))
		}
		if err != nil {
			log.Fatalf("mail: %v", err)
		}
	}
	if place := os.Getenv("NSHC_FILES"); place != "" {
		if o.Files, err = files.At(ctx, place); err != nil {
			log.Fatalf("NSHC_FILES: %v", err)
		}
	}
	// The site's files travel in the deployment package.
	if dir := os.Getenv("NSHC_SITE_DIR"); dir != "" {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			log.Fatalf("NSHC_SITE_DIR %s: not a directory (%v)", dir, err)
		}
		o.Site = os.DirFS(dir)
	}
	h, err := entry.New(b, o)
	if err != nil {
		log.Fatal(err)
	}
	if os.Getenv("AWS_LAMBDA_RUNTIME_API") == "" {
		addr := os.Getenv("NSHC_ADDR")
		if addr == "" {
			addr = "127.0.0.1:8787"
		}
		log.Printf("nshc-entry listening on %s", addr)
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
		log.Fatal(srv.ListenAndServe())
	}
	lambda.Start(func(ctx context.Context, ev events.LambdaFunctionURLRequest) (events.LambdaFunctionURLResponse, error) {
		return serve(ctx, h, ev), nil
	})
}

// serve turns a function URL event into an HTTP request for h.
func serve(ctx context.Context, h http.Handler, ev events.LambdaFunctionURLRequest) events.LambdaFunctionURLResponse {
	badReq := events.LambdaFunctionURLResponse{
		StatusCode: 400,
		Headers:    map[string]string{"content-type": "application/json", "cache-control": "no-store"},
		Body:       `{"error":"invalid"}`,
	}
	body := []byte(ev.Body)
	if ev.IsBase64Encoded {
		var err error
		if body, err = base64.StdEncoding.DecodeString(ev.Body); err != nil {
			return badReq
		}
	}
	r, err := http.NewRequestWithContext(ctx, ev.RequestContext.HTTP.Method, "http://lambda.internal/", bytes.NewReader(body))
	if err != nil {
		return badReq
	}
	r.URL = &url.URL{Path: ev.RawPath, RawQuery: ev.RawQueryString}
	r.Host, r.RemoteAddr = ev.RequestContext.DomainName, ev.RequestContext.HTTP.SourceIP
	for k, v := range ev.Headers {
		r.Header.Set(k, v)
		if strings.EqualFold(k, "host") && v != "" {
			r.Host = v
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	out := events.LambdaFunctionURLResponse{StatusCode: w.Code, Headers: map[string]string{}, Body: w.Body.String()}
	// Text goes as it is; anything else (an image or a font of the site) must
	// be base64, since the body of the answer is a JSON string.
	if !utf8.Valid(w.Body.Bytes()) {
		out.Body, out.IsBase64Encoded = base64.StdEncoding.EncodeToString(w.Body.Bytes()), true
	}
	for k, v := range w.Header() {
		out.Headers[k] = strings.Join(v, ", ")
	}
	return out
}

func sesMailer(ctx context.Context, from, region, appName string) (entry.Mailer, error) {
	var opts []func(*config.LoadOptions) error
	if region != "" {
		opts = append(opts, config.WithRegion(region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	if appName == "" {
		appName = "Native Shell Cloud"
	}
	if strings.ContainsAny(from, "\r\n<>") || !strings.Contains(from, "@") {
		return nil, fmt.Errorf("mail sender %q is not an email address", from)
	}
	c := sesv2.NewFromConfig(cfg)
	encodedFrom := fmt.Sprintf("%s <%s>", mime.QEncoding.Encode("utf-8", appName), from)
	return func(ctx context.Context, to, code string) error {
		// The code goes to the mailbox only: it is never logged.
		subject, body := entry.CodeMail(appName, code)
		_, err := c.SendEmail(ctx, &sesv2.SendEmailInput{
			FromEmailAddress: aws.String(encodedFrom),
			Destination:      &types.Destination{ToAddresses: []string{to}},
			Content: &types.EmailContent{Simple: &types.Message{
				Subject: &types.Content{Data: aws.String(subject), Charset: aws.String("UTF-8")},
				Body: &types.Body{
					Text: &types.Content{Data: aws.String(body), Charset: aws.String("UTF-8")},
				},
			}},
		})
		return err
	}, nil
}
