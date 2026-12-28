package backend

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"nshc/internal/model"
)

// DynamoKind is the kind of an AWS target whose collections are in DynamoDB.
const DynamoKind = "aws/dynamodb"

// dynamoIdentity is the identity namespace of a DynamoDB target: the one of
// every target behind the Go entry function, so a member's identity there
// is the same on PostgreSQL and on DynamoDB, and the databases of the other
// kinds, which know two namespaces, take it in a migration.
const dynamoIdentity = "aws"

// DefaultDynamoEndpoint is the local DynamoDB container nshc starts on demand.
const DefaultDynamoEndpoint = "http://127.0.0.1:58000"

// Dynamo is one target kept in a single DynamoDB table, billed by the
// request. The table has no row-level security: as on Cloudflare, the rows a
// caller reaches are scoped here, by the partition every read and write
// names. What the database itself still enforces is in the transactions: a
// write commits only while the write state lets it and the caller is an
// active member, so freezing needs no draining of writes in flight.
//
// Items, by partition key (pk) and sort key (sk):
//
//	meta   / meta                  write_state, moved_to, model_digest
//	user   / <app user id>         email, status, probe, created_at
//	ident  / <provider>|<subject>  app_user_id, created_at
//	r|<collection>|<owner> / <id>  one record; ord orders them (index "ord")
//	q|<collection>|<owner> / <request id>  the record that request made
//	flow   / <hash>                a sign-in flow and its pending code, by hash
//	limit  / <key>                 how often codes were asked for
//	mail   / mail                  ok_at, failed_at, failing_since
//	sess   / <token hash>          a session
type Dynamo struct {
	app   *model.App
	c     *dynamodb.Client
	table string
}

// DynamoConfig says where a target's table is. Endpoint is set for the local
// stand-in only; a table in an account is reached with the credentials and,
// unless Region names one, the region of the AWS SDK's default chain.
type DynamoConfig struct {
	Table    string
	Region   string
	Endpoint string
}

// OpenDynamo returns the target in the table of cfg. It makes nothing: Apply
// creates the table.
func OpenDynamo(ctx context.Context, app *model.App, cfg DynamoConfig) (*Dynamo, error) {
	var opts []func(*config.LoadOptions) error
	if cfg.Region != "" {
		opts = append(opts, config.WithRegion(cfg.Region))
	} else if cfg.Endpoint != "" {
		opts = append(opts, config.WithRegion("us-east-1"))
	}
	if cfg.Endpoint != "" {
		// The stand-in checks neither; the SDK wants credentials.
		opts = append(opts, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("nshc", "nshc", "")))
	}
	ac, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, err
	}
	c := dynamodb.NewFromConfig(ac, func(o *dynamodb.Options) {
		if cfg.Endpoint != "" {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
		}
	})
	return &Dynamo{app: app, c: c, table: cfg.Table}, nil
}

// EnsureDynamoLocal returns the endpoint of a reachable DynamoDB stand-in. A
// non-empty given must answer. With none, the local nshc-ddb container is
// used, and started if needed.
func EnsureDynamoLocal(ctx context.Context, given string, log func(string)) (string, error) {
	if given != "" {
		if err := pingDynamo(ctx, given, 5*time.Second); err != nil {
			return "", fmt.Errorf("NSHC_DDB_ENDPOINT is set but not reachable: %w", err)
		}
		return given, nil
	}
	u := DefaultDynamoEndpoint
	if pingDynamo(ctx, u, 2*time.Second) == nil {
		return u, nil
	}
	log("starting local DynamoDB (docker container nshc-ddb on :58000)")
	if exec.CommandContext(ctx, "docker", "start", "nshc-ddb").Run() != nil {
		// -sharedDb: one database whatever the credentials. -dbPath: on the
		// container's disk, so the data outlives a restart of the container.
		out, err := exec.CommandContext(ctx, "docker", "run", "-d", "--name", "nshc-ddb", "-p", "127.0.0.1:58000:8000",
			"amazon/dynamodb-local", "-jar", "DynamoDBLocal.jar", "-sharedDb", "-dbPath", ".").CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("docker run amazon/dynamodb-local: %v: %s", err, out)
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if pingDynamo(ctx, u, 2*time.Second) == nil {
			return u, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return "", errors.New("local DynamoDB did not become ready in 60s")
}

func pingDynamo(ctx context.Context, endpoint string, timeout time.Duration) error {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d, err := OpenDynamo(c, nil, DynamoConfig{Endpoint: endpoint})
	if err != nil {
		return err
	}
	_, err = d.c.ListTables(c, &dynamodb.ListTablesInput{Limit: aws.Int32(1)})
	return err
}

func (d *Dynamo) Kind() string { return dynamoIdentity }
func (d *Dynamo) API() API     { return d }
func (d *Dynamo) Close() error { return nil }

// ---- items ----

type item = map[string]types.AttributeValue

const (
	pkMeta  = "meta"
	pkUser  = "user"
	pkEmail = "email"
	pkIdent = "ident"
	pkFlow  = "flow"
	pkLimit = "limit"
	pkMail  = "mail"
	pkSess  = "sess"
	// ordIndex is the local secondary index that lists an owner's records in
	// (created_at, id) order, the order of every entry.
	ordIndex = "ord"
	// expireAttr is the table's time-to-live attribute, in Unix seconds.
	expireAttr = "expire_s"
)

func avS(s string) types.AttributeValue { return &types.AttributeValueMemberS{Value: s} }
func avN(n int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(n, 10)}
}
func avB(b bool) types.AttributeValue { return &types.AttributeValueMemberBOOL{Value: b} }

func getS(it item, k string) string {
	if v, ok := it[k].(*types.AttributeValueMemberS); ok {
		return v.Value
	}
	return ""
}

func getN(it item, k string) int64 {
	if v, ok := it[k].(*types.AttributeValueMemberN); ok {
		n, _ := strconv.ParseInt(v.Value, 10, 64)
		return n
	}
	return 0
}

func getB(it item, k string) bool {
	v, ok := it[k].(*types.AttributeValueMemberBOOL)
	return ok && v.Value
}

func key(pk, sk string) item { return item{"pk": avS(pk), "sk": avS(sk)} }

func recPK(coll, owner string) string { return "r|" + coll + "|" + owner }
func reqPK(coll, owner string) string { return "q|" + coll + "|" + owner }

// ord sorts as (created_at, id) does: the time is padded to a fixed width
// and every id is a lowercase UUID.
func ord(created int64, id string) string { return fmt.Sprintf("%016d|%s", created, id) }

func identSK(provider, subject string) string { return provider + "|" + subject }

func emailItem(email, userID string) item {
	it := key(pkEmail, strings.ToLower(strings.TrimSpace(email)))
	it["app_user_id"] = avS(userID)
	return it
}

func (d *Dynamo) get(ctx context.Context, pk, sk string) (item, error) {
	out, err := d.c.GetItem(ctx, &dynamodb.GetItemInput{TableName: &d.table, Key: key(pk, sk), ConsistentRead: aws.Bool(true)})
	if err != nil || len(out.Item) == 0 {
		return nil, err
	}
	return out.Item, nil
}

// query returns the items of one partition in key order, or in the order of
// index when one is named; limit 0 means all of them.
func (d *Dynamo) query(ctx context.Context, pk, index string, limit int) ([]item, error) {
	return d.queryAfter(ctx, pk, index, "", limit)
}

// queryAfter is query from a sort key of the index on, that key not included.
func (d *Dynamo) queryAfter(ctx context.Context, pk, index, after string, limit int) ([]item, error) {
	in := &dynamodb.QueryInput{
		TableName: &d.table, ConsistentRead: aws.Bool(true),
		KeyConditionExpression:    aws.String("pk = :pk"),
		ExpressionAttributeValues: item{":pk": avS(pk)},
	}
	if index != "" {
		in.IndexName = aws.String(index)
	}
	if after != "" {
		sortAttr := "sk"
		if index != "" {
			sortAttr = index
		}
		in.KeyConditionExpression = aws.String("pk = :pk AND #sk > :after")
		in.ExpressionAttributeNames = map[string]string{"#sk": sortAttr}
		in.ExpressionAttributeValues[":after"] = avS(after)
	}
	var out []item
	for {
		if limit > 0 {
			in.Limit = aws.Int32(int32(limit - len(out)))
		}
		page, err := d.c.Query(ctx, in)
		if err != nil {
			return nil, err
		}
		out = append(out, page.Items...)
		if len(page.LastEvaluatedKey) == 0 || (limit > 0 && len(out) >= limit) {
			return out, nil
		}
		in.ExclusiveStartKey = page.LastEvaluatedKey
	}
}

func condFailed(err error) bool {
	var e *types.ConditionalCheckFailedException
	return errors.As(err, &e)
}

// transact writes items as one transaction. When DynamoDB cancels it, codes
// holds the reason of each item, in order; refused reports the ones whose
// condition did not hold. A transaction that only collided with another is
// tried again.
func (d *Dynamo) transact(ctx context.Context, items ...types.TransactWriteItem) (codes []string, err error) {
	for try := 0; ; try++ {
		_, err = d.c.TransactWriteItems(ctx, &dynamodb.TransactWriteItemsInput{TransactItems: items})
		if err == nil {
			return nil, nil
		}
		var tc *types.TransactionCanceledException
		if !errors.As(err, &tc) {
			return nil, err
		}
		codes = nil
		collided := false
		for _, r := range tc.CancellationReasons {
			c := aws.ToString(r.Code)
			codes = append(codes, c)
			collided = collided || c == "TransactionConflict"
		}
		if !collided || try == 5 {
			return codes, err
		}
		select {
		case <-ctx.Done():
			return codes, ctx.Err()
		case <-time.After(time.Duration(try+1) * 20 * time.Millisecond):
		}
	}
}

func refused(codes []string, i int) bool {
	return i < len(codes) && codes[i] == "ConditionalCheckFailed"
}

// gateCheck is the write gate inside a transaction: the write state must be
// open, or probe for a probe user.
func (d *Dynamo) gateCheck(probe bool) types.TransactWriteItem {
	expr, vals := "write_state = :open", item{":open": avS(StateOpen)}
	if probe {
		expr, vals[":probe"] = "write_state IN (:open, :probe)", avS(StateProbe)
	}
	return types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{
		TableName: &d.table, Key: key(pkMeta, pkMeta), ConditionExpression: &expr, ExpressionAttributeValues: vals,
	}}
}

// memberCheck holds a transaction to a caller who is still an active member
// when it commits, so removing a member stops a write already on its way.
func (d *Dynamo) memberCheck(uid string) types.TransactWriteItem {
	return types.TransactWriteItem{ConditionCheck: &types.ConditionCheck{
		TableName: &d.table, Key: key(pkUser, uid),
		ConditionExpression:       aws.String("#st = :active"),
		ExpressionAttributeNames:  map[string]string{"#st": "status"},
		ExpressionAttributeValues: item{":active": avS("active")},
	}}
}

func (d *Dynamo) recItem(c *model.Collection, r Record) item {
	it := key(recPK(c.Name, r.OwnerID), r.ID)
	it["ord"] = avS(ord(r.CreatedAt, r.ID))
	it["owner_id"] = avS(r.OwnerID)
	it["request_id"] = avS(r.RequestID)
	it["request_hash"] = avS(r.RequestHash)
	it["created_at"] = avN(r.CreatedAt)
	it["updated_at"] = avN(r.UpdatedAt)
	for _, f := range c.Fields {
		switch v := r.Fields[f.Name].(type) {
		case bool:
			it["f_"+f.Name] = avB(v)
		case string:
			it["f_"+f.Name] = avS(v)
		}
	}
	return it
}

// itemRec reads a record. A field the item does not hold was added to the
// model after the record was written, and has its default.
func (d *Dynamo) itemRec(c *model.Collection, it item) Record {
	r := Record{
		ID: getS(it, "sk"), OwnerID: getS(it, "owner_id"), RequestID: getS(it, "request_id"), RequestHash: getS(it, "request_hash"),
		CreatedAt: getN(it, "created_at"), UpdatedAt: getN(it, "updated_at"), Fields: map[string]any{},
	}
	for _, f := range c.Fields {
		v, has := it["f_"+f.Name]
		switch {
		case f.Type == "boolean" && has:
			r.Fields[f.Name] = getB(it, "f_"+f.Name)
		case f.Type == "boolean":
			r.Fields[f.Name] = f.Default != nil && *f.Default
		case has:
			r.Fields[f.Name] = getS(item{"v": v}, "v")
		default:
			r.Fields[f.Name] = ""
		}
	}
	return r
}

func userItem(u AppUser) item {
	it := key(pkUser, u.ID)
	if u.Email != "" {
		it["email"] = avS(u.Email)
	}
	it["status"] = avS(u.Status)
	it["probe"] = avB(u.Probe)
	it["created_at"] = avN(u.CreatedAt)
	return it
}

func itemUser(it item) AppUser {
	return AppUser{ID: getS(it, "sk"), Email: getS(it, "email"), Status: getS(it, "status"), Probe: getB(it, "probe"), CreatedAt: getN(it, "created_at")}
}

func identItem(i IdentityRow) item {
	it := key(pkIdent, identSK(i.Provider, i.Subject))
	it["provider"] = avS(i.Provider)
	it["subject"] = avS(i.Subject)
	it["app_user_id"] = avS(i.AppUserID)
	it["created_at"] = avN(i.CreatedAt)
	return it
}

func itemIdent(it item) IdentityRow {
	return IdentityRow{Provider: getS(it, "provider"), Subject: getS(it, "subject"), AppUserID: getS(it, "app_user_id"), CreatedAt: getN(it, "created_at")}
}

func (d *Dynamo) users(ctx context.Context) ([]AppUser, error) {
	its, err := d.query(ctx, pkUser, "", 0)
	if err != nil {
		return nil, err
	}
	out := make([]AppUser, 0, len(its))
	for _, it := range its {
		out = append(out, itemUser(it))
	}
	return out, nil
}

func (d *Dynamo) identities(ctx context.Context) ([]IdentityRow, error) {
	its, err := d.query(ctx, pkIdent, "", 0)
	if err != nil {
		return nil, err
	}
	out := make([]IdentityRow, 0, len(its))
	for _, it := range its {
		out = append(out, itemIdent(it))
	}
	return out, nil
}

// batch writes requests 25 at a time, the most one call takes, and sends
// again what DynamoDB hands back unprocessed.
func (d *Dynamo) batch(ctx context.Context, reqs []types.WriteRequest) error {
	for len(reqs) > 0 {
		n := min(len(reqs), 25)
		pending := reqs[:n]
		reqs = reqs[n:]
		for try := 0; len(pending) > 0; try++ {
			out, err := d.c.BatchWriteItem(ctx, &dynamodb.BatchWriteItemInput{RequestItems: map[string][]types.WriteRequest{d.table: pending}})
			if err != nil {
				return err
			}
			if pending = out.UnprocessedItems[d.table]; len(pending) == 0 {
				break
			}
			if try == 8 {
				return fmt.Errorf("DynamoDB left %d write(s) unprocessed after %d tries", len(pending), try+1)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(try+1) * 100 * time.Millisecond):
			}
		}
	}
	return nil
}

func put(it item) types.WriteRequest {
	return types.WriteRequest{PutRequest: &types.PutRequest{Item: it}}
}

func del(pk, sk string) types.WriteRequest {
	return types.WriteRequest{DeleteRequest: &types.DeleteRequest{Key: key(pk, sk)}}
}

// ---- privileged side ----

// Apply creates the table if it is not there, and gives a new one its write
// state. A table that has one keeps it. Members written by an nshc that kept
// no email items get theirs here, before an entry that signs in by them.
func (d *Dynamo) Apply(ctx context.Context, writeState string) error {
	if err := d.ensureTable(ctx); err != nil {
		return err
	}
	it := key(pkMeta, pkMeta)
	it["write_state"], it["moved_to"], it["model_digest"] = avS(writeState), avS(""), avS(d.app.Digest())
	_, err := d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table, Item: it, ConditionExpression: aws.String("attribute_not_exists(pk)")})
	if err != nil && !condFailed(err) {
		return err
	}
	return d.indexEmails(ctx)
}

// indexEmails writes the email item of every member that has none. One that
// is there is left alone.
func (d *Dynamo) indexEmails(ctx context.Context) error {
	us, err := d.users(ctx)
	if err != nil || len(us) == 0 {
		return err
	}
	its, err := d.query(ctx, pkEmail, "", 0)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, it := range its {
		have[getS(it, "sk")] = true
	}
	for _, u := range us {
		if u.Email == "" || u.Probe {
			continue
		}
		it := emailItem(u.Email, u.ID)
		if have[getS(it, "sk")] {
			continue
		}
		_, err := d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table, Item: it, ConditionExpression: aws.String("attribute_not_exists(pk)")})
		if err != nil && !condFailed(err) {
			return err
		}
	}
	return nil
}

func (d *Dynamo) ensureTable(ctx context.Context) error {
	describe := &dynamodb.DescribeTableInput{TableName: &d.table}
	_, err := d.c.DescribeTable(ctx, describe)
	var gone *types.ResourceNotFoundException
	switch {
	case err == nil:
		return nil
	case !errors.As(err, &gone):
		return err
	}
	attr := func(n string) types.AttributeDefinition {
		return types.AttributeDefinition{AttributeName: aws.String(n), AttributeType: types.ScalarAttributeTypeS}
	}
	keys := func(sort string) []types.KeySchemaElement {
		return []types.KeySchemaElement{
			{AttributeName: aws.String("pk"), KeyType: types.KeyTypeHash},
			{AttributeName: aws.String(sort), KeyType: types.KeyTypeRange},
		}
	}
	_, err = d.c.CreateTable(ctx, &dynamodb.CreateTableInput{
		TableName: &d.table, BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{attr("pk"), attr("sk"), attr("ord")},
		KeySchema:            keys("sk"),
		LocalSecondaryIndexes: []types.LocalSecondaryIndex{{
			IndexName: aws.String(ordIndex), KeySchema: keys("ord"),
			Projection: &types.Projection{ProjectionType: types.ProjectionTypeAll},
		}},
	})
	var inUse *types.ResourceInUseException
	if err != nil && !errors.As(err, &inUse) {
		return err
	}
	if err := dynamodb.NewTableExistsWaiter(d.c).Wait(ctx, describe, 3*time.Minute); err != nil {
		return err
	}
	// Codes and sessions that have expired are deleted by the table itself.
	// A stand-in that cannot do that keeps them, which changes no answer:
	// every read compares the expiry.
	_, _ = d.c.UpdateTimeToLive(ctx, &dynamodb.UpdateTimeToLiveInput{TableName: &d.table,
		TimeToLiveSpecification: &types.TimeToLiveSpecification{AttributeName: aws.String(expireAttr), Enabled: aws.Bool(true)}})
	return nil
}

// Drop deletes the table and everything in it. A table that is not there is
// not an error.
func (d *Dynamo) Drop(ctx context.Context) error {
	_, err := d.c.DeleteTable(ctx, &dynamodb.DeleteTableInput{TableName: &d.table})
	var gone *types.ResourceNotFoundException
	if errors.As(err, &gone) {
		return nil
	}
	if err != nil {
		return err
	}
	return dynamodb.NewTableNotExistsWaiter(d.c).Wait(ctx, &dynamodb.DescribeTableInput{TableName: &d.table}, 3*time.Minute)
}

// Evolve records the new model. Items carry no schema: a field added to the
// model is read as its default from every record written before (itemRec),
// and a new collection needs nothing made.
func (d *Dynamo) Evolve(ctx context.Context, _ *model.App) error {
	_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &d.table, Key: key(pkMeta, pkMeta),
		UpdateExpression:          aws.String("SET model_digest = :d"),
		ConditionExpression:       aws.String("attribute_exists(pk)"),
		ExpressionAttributeValues: item{":d": avS(d.app.Digest())},
	})
	return err
}

func (d *Dynamo) State(ctx context.Context) (string, string, error) {
	it, err := d.get(ctx, pkMeta, pkMeta)
	if err != nil {
		return "", "", err
	}
	if it == nil {
		return "", "", fmt.Errorf("table %s holds no nshc target", d.table)
	}
	return getS(it, "write_state"), getS(it, "moved_to"), nil
}

func (d *Dynamo) Mail(ctx context.Context) (MailState, error) {
	it, err := d.get(ctx, pkMail, pkMail)
	return MailState{OK: getN(it, "ok_at"), Failed: getN(it, "failed_at"), Failing: getN(it, "failing_since")}, err
}

// SetState changes the write gate. Every write is a transaction that checks
// the state as it commits, so once this returns no earlier write can still
// commit: there is nothing in flight to wait for.
func (d *Dynamo) SetState(ctx context.Context, state, movedTo string) error {
	_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &d.table, Key: key(pkMeta, pkMeta),
		UpdateExpression:          aws.String("SET write_state = :s, moved_to = :m"),
		ConditionExpression:       aws.String("attribute_exists(pk)"),
		ExpressionAttributeValues: item{":s": avS(state), ":m": avS(movedTo)},
	})
	return err
}

// ProveGate attempts a write behind the gate, as the API's writes are, and
// expects the gate to refuse it. A write that got through is removed.
func (d *Dynamo) ProveGate(ctx context.Context) error {
	codes, err := d.transact(ctx, d.gateCheck(false),
		types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: key("gate", "probe")}})
	if err == nil {
		_, _ = d.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &d.table, Key: key("gate", "probe")})
		return errors.New("write gate did not reject a write")
	}
	if refused(codes, 0) {
		return nil
	}
	return fmt.Errorf("write gate: %w", err)
}

func (d *Dynamo) Export(ctx context.Context) (*Snapshot, error) {
	s := &Snapshot{Data: map[string][]Record{}}
	meta, err := d.get(ctx, pkMeta, pkMeta)
	if err != nil {
		return nil, err
	}
	if meta == nil {
		return nil, fmt.Errorf("table %s holds no nshc target", d.table)
	}
	s.ModelDigest = getS(meta, "model_digest")
	if s.Users, err = d.users(ctx); err != nil {
		return nil, err
	}
	if s.Identities, err = d.identities(ctx); err != nil {
		return nil, err
	}
	// Records live under their owner, and every owner is a user.
	for ci := range d.app.Collections {
		c := &d.app.Collections[ci]
		var out []Record
		for _, u := range s.Users {
			its, err := d.query(ctx, recPK(c.Name, u.ID), "", 0)
			if err != nil {
				return nil, err
			}
			for _, it := range its {
				out = append(out, d.itemRec(c, it))
			}
		}
		s.Data[c.Name] = out
	}
	s.Sort()
	return s, nil
}

// Import loads a snapshot into an empty target. It is not one transaction:
// a failure part of the way leaves a partial copy, which the caller isolates
// and which Verify would refuse in any case.
func (d *Dynamo) Import(ctx context.Context, s *Snapshot) error {
	have, err := d.query(ctx, pkUser, "", 1)
	if err != nil {
		return err
	}
	if len(have) != 0 {
		return errors.New("import target is not empty")
	}
	var reqs []types.WriteRequest
	for _, u := range s.Users {
		reqs = append(reqs, put(userItem(u)))
		if u.Email != "" && !u.Probe {
			reqs = append(reqs, put(emailItem(u.Email, u.ID)))
		}
	}
	for _, i := range s.Identities {
		reqs = append(reqs, put(identItem(i)))
	}
	for ci := range d.app.Collections {
		c := &d.app.Collections[ci]
		for _, r := range s.Data[c.Name] {
			ptr := key(reqPK(c.Name, r.OwnerID), r.RequestID)
			ptr["id"] = avS(r.ID)
			reqs = append(reqs, put(d.recItem(c, r)), put(ptr))
		}
	}
	return d.batch(ctx, reqs)
}

func (d *Dynamo) PlanMembers(ctx context.Context, emails []string) (MemberDiff, error) {
	us, err := d.users(ctx)
	if err != nil {
		return MemberDiff{}, err
	}
	return diffMembers(emails, us), nil
}

// ApplyMembers applies the diff one member at a time. Each step is safe to
// repeat, and a sync that stopped part of the way is finished by the next.
func (d *Dynamo) ApplyMembers(ctx context.Context, m MemberDiff) error {
	us, err := d.users(ctx)
	if err != nil {
		return err
	}
	byEmail := map[string]AppUser{}
	for _, u := range us {
		if u.Email != "" && !u.Probe {
			byEmail[u.Email] = u
		}
	}
	setStatus := func(u AppUser, status string) error {
		_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &d.table, Key: key(pkUser, u.ID),
			UpdateExpression:          aws.String("SET #st = :s"),
			ConditionExpression:       aws.String("attribute_exists(pk)"),
			ExpressionAttributeNames:  map[string]string{"#st": "status"},
			ExpressionAttributeValues: item{":s": avS(status)},
		})
		return err
	}
	for _, e := range m.Invite {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if _, dup := byEmail[e]; dup {
			continue
		}
		u := AppUser{ID: NewUUID(), Email: e, Status: "invited", CreatedAt: NowMS()}
		codes, err := d.transact(ctx,
			types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: emailItem(e, u.ID), ConditionExpression: aws.String("attribute_not_exists(pk)")}},
			types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: userItem(u), ConditionExpression: aws.String("attribute_not_exists(pk)")}})
		if err != nil && !refused(codes, 0) {
			return err
		}
	}
	if len(m.Reactivate) > 0 {
		ids, err := d.identities(ctx)
		if err != nil {
			return err
		}
		bound := map[string]bool{}
		for _, i := range ids {
			bound[i.AppUserID] = true
		}
		for _, e := range m.Reactivate {
			u, ok := byEmail[e]
			if !ok {
				continue
			}
			status := "invited"
			if bound[u.ID] {
				status = "active"
			}
			if err := setStatus(u, status); err != nil {
				return err
			}
		}
	}
	for _, e := range m.Disable {
		if u, ok := byEmail[e]; ok {
			if err := setStatus(u, "disabled"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (d *Dynamo) AddProbe(ctx context.Context, id *Identity) error {
	now := NowMS()
	u := AppUser{ID: NewUUID(), Status: "active", Probe: true, CreatedAt: now}
	i := IdentityRow{Provider: dynamoIdentity, Subject: id.Subject, AppUserID: u.ID, CreatedAt: now}
	_, err := d.transact(ctx,
		types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: userItem(u)}},
		types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: identItem(i), ConditionExpression: aws.String("attribute_not_exists(pk)")}})
	return err
}

func (d *Dynamo) RemoveProbes(ctx context.Context) (int, error) {
	us, err := d.users(ctx)
	if err != nil {
		return 0, err
	}
	ids, err := d.identities(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	var reqs []types.WriteRequest
	for _, u := range us {
		if !u.Probe {
			continue
		}
		for _, c := range d.app.Collections {
			its, err := d.query(ctx, recPK(c.Name, u.ID), "", 0)
			if err != nil {
				return 0, err
			}
			for _, it := range its {
				reqs = append(reqs, del(getS(it, "pk"), getS(it, "sk")), del(reqPK(c.Name, u.ID), getS(it, "request_id")))
				total++
			}
		}
		for _, i := range ids {
			if i.AppUserID == u.ID {
				reqs = append(reqs, del(pkIdent, identSK(i.Provider, i.Subject)))
			}
		}
		reqs = append(reqs, del(pkUser, u.ID))
	}
	return total, d.batch(ctx, reqs)
}

func (d *Dynamo) Sessions(ctx context.Context, now int64) ([]Session, error) {
	its, err := d.query(ctx, pkSess, "", 0)
	if err != nil {
		return nil, err
	}
	var out []Session
	for _, it := range its {
		if s := (Session{TokenHash: getS(it, "sk"), Email: getS(it, "email"), ExpiresAt: getN(it, "expires_at"), CreatedAt: getN(it, "created_at")}); s.ExpiresAt > now {
			out = append(out, s)
		}
	}
	return out, nil
}

func sessionItem(s Session) item {
	it := key(pkSess, s.TokenHash)
	it["email"], it["expires_at"], it["created_at"] = avS(s.Email), avN(s.ExpiresAt), avN(s.CreatedAt)
	it[expireAttr] = avN(s.ExpiresAt/1000 + 1)
	return it
}

func (d *Dynamo) AddSessions(ctx context.Context, ss []Session) error {
	for _, s := range ss {
		_, err := d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table, Item: sessionItem(s), ConditionExpression: aws.String("attribute_not_exists(pk)")})
		if err != nil && !condFailed(err) {
			return err
		}
	}
	return nil
}

// ---- API: what the entry does for a signed-in caller ----

// resolve returns the app user of an identity, nil for one that is not bound.
func (d *Dynamo) resolve(ctx context.Context, id *Identity) (*AppUser, error) {
	if id == nil || id.Provider != dynamoIdentity {
		return nil, apiErr(401, "unauthenticated", "")
	}
	bound, err := d.get(ctx, pkIdent, identSK(dynamoIdentity, id.Subject))
	if err != nil || bound == nil {
		return nil, err
	}
	it, err := d.get(ctx, pkUser, getS(bound, "app_user_id"))
	if err != nil || it == nil {
		return nil, err
	}
	u := itemUser(it)
	return &u, nil
}

func (d *Dynamo) member(ctx context.Context, id *Identity) (*AppUser, error) {
	u, err := d.resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	if u == nil || u.Status != "active" {
		return nil, apiErr(403, "not_member", "")
	}
	return u, nil
}

// gate is the answer for a write the write state does not let u make, nil
// when it does.
func (d *Dynamo) gate(ctx context.Context, u *AppUser) error {
	s, m, err := d.State(ctx)
	if err != nil {
		return err
	}
	switch {
	case s == StateOpen, s == StateProbe && u != nil && u.Probe:
		return nil
	case s == StateMoved:
		return &APIError{Status: 409, Code: "moved", Location: m}
	}
	return apiErr(409, "frozen", "")
}

// closed is what a write answers after its transaction's gate refused it.
func (d *Dynamo) closed(ctx context.Context, u *AppUser) error {
	if err := d.gate(ctx, u); err != nil {
		return err
	}
	// The state changed back between the transaction and this read.
	return apiErr(409, "frozen", "")
}

// SignIn binds an identity on its first sign-in, by the rule of every
// target: a mailbox opens the invited account of that address, once, and
// never one that already has an identity.
func (d *Dynamo) SignIn(ctx context.Context, id *Identity) error {
	u, err := d.resolve(ctx, id)
	if err != nil {
		return err
	}
	if u == nil {
		if err := d.gate(ctx, nil); err != nil {
			return err
		}
		email := strings.ToLower(strings.TrimSpace(id.Email))
		if !id.EmailVerified || email == "" {
			return apiErr(403, "forbidden", "")
		}
		link := apiErr(403, "link_required", "no invite for this email, or the member already has an identity; use the link flow")
		var invited *AppUser
		if em, err := d.get(ctx, pkEmail, email); err != nil {
			return err
		} else if em != nil {
			uit, err := d.get(ctx, pkUser, getS(em, "app_user_id"))
			if err != nil {
				return err
			}
			if uit != nil {
				u := itemUser(uit)
				if u.Email == email && u.Status == "invited" && !u.Probe {
					ids, err := d.identities(ctx)
					if err != nil {
						return err
					}
					bound := false
					for _, i := range ids {
						if i.AppUserID == u.ID {
							bound = true
							break
						}
					}
					if !bound {
						invited = &u
					}
				}
			}
		}
		if invited == nil {
			return link
		}
		row := IdentityRow{Provider: dynamoIdentity, Subject: id.Subject, AppUserID: invited.ID, CreatedAt: NowMS()}
		codes, err := d.transact(ctx, d.gateCheck(false),
			types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: identItem(row), ConditionExpression: aws.String("attribute_not_exists(pk)")}},
			types.TransactWriteItem{Update: &types.Update{
				TableName: &d.table, Key: key(pkUser, invited.ID),
				UpdateExpression:          aws.String("SET #st = :active"),
				ConditionExpression:       aws.String("#st = :invited"),
				ExpressionAttributeNames:  map[string]string{"#st": "status"},
				ExpressionAttributeValues: item{":active": avS("active"), ":invited": avS("invited")},
			}})
		switch {
		case refused(codes, 0):
			return d.closed(ctx, nil)
		case refused(codes, 2):
			return link
		case err != nil && !refused(codes, 1): // refused 1: the same sign-in, twice at once
			return err
		}
		if u, err = d.resolve(ctx, id); err != nil {
			return err
		}
		if u == nil {
			return link
		}
	}
	if u.Status != "active" {
		return apiErr(403, "not_member", "")
	}
	return nil
}

func (d *Dynamo) coll(name string) (*model.Collection, error) {
	c := d.app.Collection(name)
	if c == nil {
		return nil, apiErr(404, "not_found", "unknown collection")
	}
	return c, nil
}

func (d *Dynamo) List(ctx context.Context, id *Identity, coll string) ([]Record, error) {
	return d.ListAfter(ctx, id, coll, Cursor{})
}

func (d *Dynamo) ListAfter(ctx context.Context, id *Identity, coll string, after Cursor) ([]Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return nil, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return nil, err
	}
	// The partition is the owner's: no other caller's records can be in it.
	its, err := d.queryAfter(ctx, recPK(c.Name, u.ID), ordIndex, ord(after.CreatedAt, after.ID), PageSize)
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(its))
	for _, it := range its {
		out = append(out, d.itemRec(c, it))
	}
	return out, nil
}

func (d *Dynamo) Get(ctx context.Context, id *Identity, coll, rec string) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if !recID(rec) {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	it, err := d.get(ctx, recPK(c.Name, u.ID), rec)
	if err != nil {
		return Record{}, err
	}
	if it == nil {
		return Record{}, apiErr(404, "not_found_or_forbidden", "")
	}
	return d.itemRec(c, it), nil
}

func (d *Dynamo) Create(ctx context.Context, id *Identity, coll string, in map[string]any, requestID string) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if err := d.gate(ctx, u); err != nil {
		return Record{}, err
	}
	if len(requestID) < 1 || len(requestID) > 64 {
		return Record{}, apiErr(400, "invalid", "request_id required")
	}
	fields, err := model.NormalizeFields(c, in, false)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	hash := model.RequestHash(c, fields)
	free := aws.String("attribute_not_exists(pk)")
	for try := 0; ; try++ {
		now := NowMS()
		r := Record{ID: NewUUID(), OwnerID: u.ID, RequestID: requestID, RequestHash: hash, Fields: fields, CreatedAt: now, UpdatedAt: now}
		ptr := key(reqPK(c.Name, u.ID), requestID)
		ptr["id"] = avS(r.ID)
		codes, err := d.transact(ctx, d.gateCheck(u.Probe), d.memberCheck(u.ID),
			types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: ptr, ConditionExpression: free}},
			types.TransactWriteItem{Put: &types.Put{TableName: &d.table, Item: d.recItem(c, r), ConditionExpression: free}})
		switch {
		case err == nil:
			return r, nil
		case refused(codes, 0):
			return Record{}, d.closed(ctx, u)
		case refused(codes, 1):
			return Record{}, apiErr(403, "not_member", "")
		case !refused(codes, 2):
			return Record{}, err
		}
		// The request id was used before. A retry returns the record as it is
		// now; it conflicts only if the first request with this id carried
		// different content.
		var it item
		if had, err := d.get(ctx, reqPK(c.Name, u.ID), requestID); err != nil {
			return Record{}, err
		} else if had != nil {
			if it, err = d.get(ctx, recPK(c.Name, u.ID), getS(had, "id")); err != nil {
				return Record{}, err
			}
		}
		if it == nil {
			// Deleted since the transaction saw it: the id is free again.
			if try < 2 {
				continue
			}
			return Record{}, errors.New("request id kept changing hands; try again")
		}
		if getS(it, "request_hash") != hash {
			return Record{}, apiErr(409, "request_conflict", "request_id reused with different content")
		}
		return d.itemRec(c, it), nil
	}
}

// recID says whether s can be the id of a record at all.
func recID(s string) bool { return len(s) == 36 }

func (d *Dynamo) Update(ctx context.Context, id *Identity, coll, rec string, in map[string]any) (Record, error) {
	c, err := d.coll(coll)
	if err != nil {
		return Record{}, err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return Record{}, err
	}
	if err := d.gate(ctx, u); err != nil {
		return Record{}, err
	}
	patch, err := model.NormalizeFields(c, in, true)
	if err != nil {
		return Record{}, apiErr(400, "invalid", err.Error())
	}
	missing := apiErr(404, "not_found_or_forbidden", "")
	if !recID(rec) {
		return Record{}, missing
	}
	set, names, vals := "SET updated_at = :now", map[string]string{}, item{":now": avN(NowMS())}
	for i, f := range c.Fields { // model order, declared names only
		v, ok := patch[f.Name]
		if !ok {
			continue
		}
		n, p := fmt.Sprintf("#f%d", i), fmt.Sprintf(":v%d", i)
		set += ", " + n + " = " + p
		names[n] = "f_" + f.Name
		if b, isBool := v.(bool); isBool {
			vals[p] = avB(b)
		} else {
			vals[p] = avS(fmt.Sprint(v))
		}
	}
	upd := &types.Update{
		TableName: &d.table, Key: key(recPK(c.Name, u.ID), rec),
		UpdateExpression: &set, ConditionExpression: aws.String("attribute_exists(pk)"), ExpressionAttributeValues: vals,
	}
	if len(names) > 0 {
		upd.ExpressionAttributeNames = names
	}
	codes, err := d.transact(ctx, d.gateCheck(u.Probe), d.memberCheck(u.ID), types.TransactWriteItem{Update: upd})
	switch {
	case refused(codes, 0):
		return Record{}, d.closed(ctx, u)
	case refused(codes, 1):
		return Record{}, apiErr(403, "not_member", "")
	case refused(codes, 2):
		return Record{}, missing
	case err != nil:
		return Record{}, err
	}
	it, err := d.get(ctx, recPK(c.Name, u.ID), rec)
	if err != nil {
		return Record{}, err
	}
	if it == nil {
		return Record{}, missing
	}
	return d.itemRec(c, it), nil
}

func (d *Dynamo) Delete(ctx context.Context, id *Identity, coll, rec string) error {
	c, err := d.coll(coll)
	if err != nil {
		return err
	}
	u, err := d.member(ctx, id)
	if err != nil {
		return err
	}
	if err := d.gate(ctx, u); err != nil {
		return err
	}
	missing := apiErr(404, "not_found_or_forbidden", "")
	if !recID(rec) {
		return missing
	}
	it, err := d.get(ctx, recPK(c.Name, u.ID), rec)
	if err != nil {
		return err
	}
	if it == nil {
		return missing
	}
	// The record's request id goes with it: a retry of that request after
	// the delete makes a new record, as on every target.
	codes, err := d.transact(ctx, d.gateCheck(u.Probe), d.memberCheck(u.ID),
		types.TransactWriteItem{Delete: &types.Delete{TableName: &d.table, Key: key(recPK(c.Name, u.ID), rec), ConditionExpression: aws.String("attribute_exists(pk)")}},
		types.TransactWriteItem{Delete: &types.Delete{TableName: &d.table, Key: key(reqPK(c.Name, u.ID), getS(it, "request_id"))}})
	switch {
	case refused(codes, 0):
		return d.closed(ctx, u)
	case refused(codes, 1):
		return apiErr(403, "not_member", "")
	case refused(codes, 2):
		return missing
	}
	return err
}

// ---- AuthStore: sign-in state for the entry function ----

func (d *Dynamo) CanSignIn(ctx context.Context, email string) (bool, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return false, nil
	}
	em, err := d.get(ctx, pkEmail, email)
	if err != nil || em == nil {
		return false, err
	}
	uit, err := d.get(ctx, pkUser, getS(em, "app_user_id"))
	if err != nil || uit == nil {
		return false, err
	}
	u := itemUser(uit)
	return !u.Probe && (u.Status == "invited" || u.Status == "active"), nil
}

func (d *Dynamo) Take(ctx context.Context, name string, now, window int64, max int) (bool, error) {
	since := avN(now - window) // a window that began then, or before, is over
	for range 3 {
		_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
			TableName: &d.table, Key: key(pkLimit, name),
			UpdateExpression:          aws.String("SET uses = uses + :one"),
			ConditionExpression:       aws.String("window_start > :since AND uses < :max"),
			ExpressionAttributeValues: item{":one": avN(1), ":since": since, ":max": avN(int64(max))},
		})
		if err == nil || !condFailed(err) {
			return err == nil, err
		}
		it := key(pkLimit, name)
		it["window_start"], it["uses"], it[expireAttr] = avN(now), avN(1), avN((now+window)/1000+60)
		_, err = d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table, Item: it,
			ConditionExpression:       aws.String("attribute_not_exists(pk) OR window_start <= :since"),
			ExpressionAttributeValues: item{":since": since}})
		if err == nil || !condFailed(err) {
			return err == nil, err
		}
		// Used up, or another request began the window between the two.
	}
	return false, nil
}

func (d *Dynamo) Release(ctx context.Context, keys ...string) error {
	for _, k := range keys {
		if _, err := d.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &d.table, Key: key(pkLimit, k)}); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dynamo) IssueCode(ctx context.Context, flow, email, codeHash string, now, ttl, gap int64) (bool, error) {
	it := key(pkFlow, flow)
	it["email"], it["code_hash"], it["expires_at"], it["attempts"], it["sent_at"] = avS(email), avS(codeHash), avN(now+ttl), avN(0), avN(now)
	it[expireAttr] = avN((now+ttl)/1000 + 60)
	_, err := d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table, Item: it,
		ConditionExpression:       aws.String("attribute_not_exists(pk) OR sent_at <= :before"),
		ExpressionAttributeValues: item{":before": avN(now - gap)}})
	if condFailed(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *Dynamo) UseCode(ctx context.Context, flow, codeHash string, now int64, maxAttempts int) (bool, error) {
	// Count the attempt first, so parallel guesses cannot exceed the limit.
	_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: &d.table, Key: key(pkFlow, flow),
		UpdateExpression:          aws.String("SET attempts = attempts + :one"),
		ConditionExpression:       aws.String("attribute_exists(pk) AND expires_at > :now AND attempts < :max"),
		ExpressionAttributeValues: item{":one": avN(1), ":now": avN(now), ":max": avN(int64(maxAttempts))},
	})
	if condFailed(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	// Deleting the matching item is the check: one code signs in once.
	_, err = d.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: &d.table, Key: key(pkFlow, flow),
		ConditionExpression:       aws.String("code_hash = :h AND expires_at > :now"),
		ExpressionAttributeValues: item{":h": avS(codeHash), ":now": avN(now)},
	})
	if condFailed(err) {
		return false, nil
	}
	return err == nil, err
}

func (d *Dynamo) RecordMail(ctx context.Context, ok bool, now int64) error {
	expr := "SET ok_at = :now REMOVE failing_since"
	if !ok {
		expr = "SET failed_at = :now, failing_since = if_not_exists(failing_since, :now)"
	}
	_, err := d.c.UpdateItem(ctx, &dynamodb.UpdateItemInput{TableName: &d.table, Key: key(pkMail, pkMail),
		UpdateExpression: &expr, ExpressionAttributeValues: item{":now": avN(now)}})
	return err
}

func (d *Dynamo) CreateSession(ctx context.Context, tokenHash, email string, now, ttl int64) error {
	_, err := d.c.PutItem(ctx, &dynamodb.PutItemInput{TableName: &d.table,
		Item: sessionItem(Session{TokenHash: tokenHash, Email: email, ExpiresAt: now + ttl, CreatedAt: now})})
	return err
}

func (d *Dynamo) SessionEmail(ctx context.Context, tokenHash string, now int64) (string, bool, error) {
	it, err := d.get(ctx, pkSess, tokenHash)
	if err != nil || it == nil || getN(it, "expires_at") <= now {
		return "", false, err
	}
	return getS(it, "email"), true, nil
}

func (d *Dynamo) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := d.c.DeleteItem(ctx, &dynamodb.DeleteItemInput{TableName: &d.table, Key: key(pkSess, tokenHash)})
	return err
}
