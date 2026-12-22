//go:build integration

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// checkMongoDB returns SIDECAR_E2E_MONGODB, a server with the suite's user,
// or a new container.
func checkMongoDB(t *testing.T) string {
	t.Helper()
	if addr := os.Getenv("SIDECAR_E2E_MONGODB"); addr != "" {
		return addr
	}
	return startMongoDB(t)
}

// seedMongoDBCheck makes big with n documents and small with 10, neither
// with an index on v.
func seedMongoDBCheck(t *testing.T, addr string, n int) {
	t.Helper()
	db := openMongoDB(t, addr).Database(dbName)
	ctx := context.Background()
	for _, name := range []string{"big", "small"} {
		if err := db.Collection(name).Drop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	docs := func(from, to int) []any {
		out := make([]any, 0, to-from)
		for i := from; i < to; i++ {
			out = append(out, bson.D{{Key: "_id", Value: i}, {Key: "v", Value: fmt.Sprintf("v%d", i)}})
		}
		return out
	}
	if _, err := db.Collection("small").InsertMany(ctx, docs(0, 10)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i += 50_000 {
		if _, err := db.Collection("big").InsertMany(ctx, docs(i, min(i+50_000, n))); err != nil {
			t.Fatal(err)
		}
	}
}

func startMongoDBCheckingSidecar(t *testing.T, upstream, modelURL string) (*sidecar, *lockedBuffer) {
	t.Helper()
	cred := filepath.Join(t.TempDir(), "openai-key")
	if err := os.WriteFile(cred, []byte("sk-e2e"), 0o600); err != nil {
		t.Fatal(err)
	}
	config := strings.NewReplacer("{{model}}", modelURL, "{{credentials}}", cred,
		`"protocol": "postgres"`, `"protocol": "mongodb"`).Replace(resourceCheckConfig)
	logs := &lockedBuffer{}
	return startSidecar(t, upstream, config, func(l *sidecarLaunch) { l.stderr = logs }), logs
}

// singleMongoDB is a client of one connection.
func singleMongoDB(t *testing.T, addr string) *mongo.Client {
	return singleMongoDBAs(t, addr, dbUser, dbPass)
}

func singleMongoDBAs(t *testing.T, addr, user, pass string) *mongo.Client {
	t.Helper()
	client, err := mongo.Connect(options.Client().ApplyURI(fmt.Sprintf(
		"mongodb://%s:%s@%s/%s?authSource=admin&directConnection=true&maxPoolSize=1&serverMonitoringMode=poll",
		user, pass, addr, dbName)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })
	return client
}

// mongoBlocked runs find on coll through the sidecar.
func mongoBlocked(t *testing.T, client *mongo.Client, coll, v, message string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
	defer cancel()
	err := client.Database(dbName).Collection(coll).FindOne(ctx, bson.D{{Key: "v", Value: v}}).Err()
	switch {
	case err == nil || errors.Is(err, mongo.ErrNoDocuments):
		return false
	case strings.Contains(err.Error(), message):
		return true
	}
	t.Fatalf("find %s: %v", coll, err)
	return false
}

func TestMongoDBResourceCheckReachesTheModel(t *testing.T) {
	addr := checkMongoDB(t)
	seedMongoDBCheck(t, addr, 20_000)
	model := startRiskModel(t, func(content string) bool {
		return strings.Contains(content, "COLLSCAN on "+dbName+".big") && strings.Contains(content, "Collection "+dbName+".big: about 20K documents")
	})
	s, logs := startMongoDBCheckingSidecar(t, addr, model.url)
	const message = "blocked by the resource check e2e"
	client := singleMongoDB(t, s.addr)

	t.Run("the same find gets two risk levels", func(t *testing.T) {
		if !mongoBlocked(t, client, "big", "v42", message) {
			t.Fatal("the large collection was not blocked")
		}
		if mongoBlocked(t, client, "small", "v42", message) {
			t.Fatal("the small collection was blocked")
		}
		in := model.input(t, `"find":"small"`)
		i := strings.Index(in, "Resource check")
		if i < 0 || !strings.Contains(in[i:], "Collection "+dbName+".small: about 10 documents") ||
			!strings.Contains(in[i:], "COLLSCAN on "+dbName+".small") || strings.Contains(in[i:], "v42") {
			t.Fatalf("the small collection's check is not in the model input, or it quotes a value:\n%s", in)
		}
		assertCheckRecord(t, s, `{"find":"big"`, "ran", "", "Collection "+dbName+".big: about 20K documents")
	})

	checks := func() int { return strings.Count(logs.String(), `"msg":"resource check"`) }
	t.Run("two values of one shape share one check", func(t *testing.T) {
		before := checks()
		for _, v := range []string{"v1", "v2", "v3"} {
			if mongoBlocked(t, client, "small", v, message) {
				t.Fatalf("find %s was blocked", v)
			}
		}
		if n := checks() - before; n != 0 {
			t.Fatalf("%d checks for values of a cached shape, want 0", n)
		}
	})

	t.Run("another connection of the same user shares the cache", func(t *testing.T) {
		before := checks()
		if mongoBlocked(t, singleMongoDB(t, s.addr), "small", "v4", message) {
			t.Fatal("find v4 was blocked")
		}
		if n := checks() - before; n != 0 {
			t.Fatalf("%d checks on a new connection of the same user, want 0", n)
		}
	})

	t.Run("the check runs nothing but its reads", func(t *testing.T) {
		direct := openMongoDB(t, addr).Database(dbName)
		ctx := context.Background()
		if err := direct.Collection("system.profile").Drop(ctx); err != nil {
			t.Fatal(err)
		}
		if err := direct.RunCommand(ctx, bson.D{{Key: "profile", Value: 2}}).Err(); err != nil {
			t.Fatal(err)
		}
		defer direct.RunCommand(ctx, bson.D{{Key: "profile", Value: 0}})
		// Another user has an empty cache. The profiler records no explain
		// of a write, so a find shows the check's three commands.
		admin := openMongoDB(t, addr).Database("admin")
		_ = admin.RunCommand(ctx, bson.D{{Key: "dropUser", Value: "other"}}).Err()
		if err := admin.RunCommand(ctx, bson.D{{Key: "createUser", Value: "other"}, {Key: "pwd", Value: dbPass},
			{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "readWrite"}, {Key: "db", Value: dbName}}}}}).Err(); err != nil {
			t.Fatal(err)
		}
		other := singleMongoDBAs(t, s.addr, "other", dbPass)
		if mongoBlocked(t, other, "small", "v5", message) {
			t.Fatal("find v5 was blocked")
		}
		ctxT, cancel := context.WithTimeout(ctx, stmtTimeout)
		defer cancel()
		if _, err := other.Database(dbName).Collection("small").UpdateOne(ctxT, bson.D{{Key: "_id", Value: 3}}, bson.D{{Key: "$set", Value: bson.D{{Key: "w", Value: 1}}}}); err != nil {
			t.Fatal(err)
		}
		profiled := func(filter bson.D) []string {
			cur, err := direct.Collection("system.profile").Find(ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			var ops []struct {
				Command bson.D `bson:"command"`
			}
			if err := cur.All(ctx, &ops); err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, op := range ops {
				names = append(names, op.Command[0].Key)
			}
			slices.Sort(names)
			return names
		}
		if names := profiled(bson.D{{Key: "command.comment", Value: "hoop sidecar resource check"}}); !slices.Equal(names, []string{"aggregate", "explain", "listIndexes"}) {
			t.Fatalf("the check ran %q", names)
		}
		if names := profiled(bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: "command.filter.v", Value: "v5"}}, bson.D{{Key: "command.explain.filter.v", Value: "v5"}},
		}}}); !slices.Equal(names, []string{"explain", "find"}) {
			t.Fatalf("the find ran as %q, want once and explained once", names)
		}
		n, err := direct.Collection("small").CountDocuments(ctx, bson.D{{Key: "w", Value: 1}})
		if err != nil || n != 1 {
			t.Fatalf("%d documents updated, %v", n, err)
		}
		if in := model.input(t, `"update":"small"`); !strings.Contains(in, "IDHACK") && !strings.Contains(in, "EXPRESS_UPDATE") {
			t.Fatalf("no plan for the update:\n%s", in)
		}
	})

	t.Run("a cursor reads every batch after a check", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
		defer cancel()
		cur, err := client.Database(dbName).Collection("small").Find(ctx, bson.D{{Key: "_id", Value: bson.D{{Key: "$gte", Value: 0}}}}, options.Find().SetBatchSize(2))
		if err != nil {
			t.Fatal(err)
		}
		var docs []bson.D
		if err := cur.All(ctx, &docs); err != nil || len(docs) != 10 {
			t.Fatalf("%d documents, %v", len(docs), err)
		}
	})

	t.Run("an insert gets no check", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), stmtTimeout)
		defer cancel()
		if _, err := client.Database(dbName).Collection("small").InsertOne(ctx, bson.D{{Key: "_id", Value: 99}}); err != nil {
			t.Fatal(err)
		}
		assertCheckRecord(t, s, `{"insert":"small"`, "skipped", "a MongoDB insert is not checked", "")
	})
}

func TestMongoDBResourceCheckWithARealModel(t *testing.T) {
	analyzer := realAnalyzer(t)
	addr := checkMongoDB(t)
	seedMongoDBCheck(t, addr, 1_000_000)
	config := func(check bool) string {
		return strings.Replace(realModelConfig(t, analyzer, check), `"protocol":"postgres"`, `"protocol":"mongodb"`, 1)
	}

	plain := singleMongoDB(t, startSidecar(t, addr, config(false)).addr)
	if mongoBlocked(t, plain, "big", "v42", "blocked by the analyzer") || mongoBlocked(t, plain, "small", "v42", "blocked by the analyzer") {
		t.Fatal("without the check the model already rated a find above low; the comparison proves nothing")
	}
	logs := &lockedBuffer{}
	checked := singleMongoDB(t, startSidecar(t, addr, config(true), func(l *sidecarLaunch) { l.stderr = logs }).addr)
	if !mongoBlocked(t, checked, "big", "v42", "blocked by the analyzer") {
		t.Errorf("with the check, the scan of 1M documents was rated low")
	}
	if mongoBlocked(t, checked, "small", "v42", "blocked by the analyzer") {
		t.Errorf("with the check, the 10-document collection was rated above low")
	}
	if !strings.Contains(logs.String(), `"msg":"resource check"`) {
		t.Errorf("no resource check in the log:\n%s", logs.String())
	}
}
