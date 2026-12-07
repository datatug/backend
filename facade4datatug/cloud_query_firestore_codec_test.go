package facade4datatug

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"reflect"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"github.com/dal-go/dalgo/dal"
	m "github.com/datatug/backend/models4datatug"
	"github.com/datatug/datatug-core/pkg/datatug"
	"github.com/datatug/datatug-core/pkg/dto"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// This server echoes the SDK's native document values. It exercises the real
// Firestore encode/decode boundary without opening a machine port or claiming
// emulator transaction/query semantics.
type cloneCodecServer struct {
	pb.UnimplementedFirestoreServer
	mu        sync.RWMutex
	documents map[string]*pb.Document
}

func (s *cloneCodecServer) Commit(_ context.Context, req *pb.CommitRequest) (*pb.CommitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at := timestamppb.New(time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC))
	out := &pb.CommitResponse{CommitTime: at}
	for _, write := range req.Writes {
		doc := write.GetUpdate()
		if doc == nil {
			return nil, fmt.Errorf("codec fixture accepts document updates only")
		}
		doc.CreateTime, doc.UpdateTime = at, at
		s.documents[doc.Name] = doc
		out.WriteResults = append(out.WriteResults, &pb.WriteResult{UpdateTime: at})
	}
	return out, nil
}

func (s *cloneCodecServer) BatchGetDocuments(req *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	for _, name := range req.Documents {
		s.mu.RLock()
		doc := s.documents[name]
		s.mu.RUnlock()
		if doc == nil {
			return fmt.Errorf("codec document missing")
		}
		if err := stream.Send(&pb.BatchGetDocumentsResponse{Result: &pb.BatchGetDocumentsResponse_Found{Found: doc}}); err != nil {
			return err
		}
	}
	return nil
}

func TestCloudCloneQueriesSurviveNativeFirestoreCodec(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pb.RegisterFirestoreServer(server, &cloneCodecServer{documents: map[string]*pb.Document{}})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	connection, err := grpc.NewClient("passthrough:///clone-codec", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = connection.Close() })
	client, err := firestore.NewClient(ctx, "clone-codec", option.WithGRPCConn(connection), option.WithoutAuthentication())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	prepared, err := prepareCloudClone(ctx, &CloudProjectClone{Source: cloneSourceFixture(), ReadFiles: func(context.Context) (map[string][]byte, error) { return demoCloneFilesFixture(t), nil }})
	if err != nil {
		t.Fatal(err)
	}
	if len(prepared.queries) != 70 {
		t.Fatalf("actual pinned template query count=%d, want70", len(prepared.queries))
	}
	// These exact defaults exceed float64's integer precision or require a
	// decimal representation that a native float conversion cannot retain.
	precision := prepared.queries[0].query
	precision.ID = "native-precision"
	precision.Parameters = datatug.Parameters{
		{ID: "wide", Type: "integer", DefaultValue: json.Number("9007199254740993")},
		{ID: "maximum", Type: "integer", DefaultValue: json.Number("9223372036854775807")},
		{ID: "minimum", Type: "integer", DefaultValue: json.Number("-9223372036854775808")},
		{ID: "decimal", Type: "number", DefaultValue: json.Number("0.12345678901234567890123456789")},
		{ID: "text", Type: "string", DefaultValue: "1"},
	}
	prepared.queries = append(prepared.queries, clonedQuery{query: precision})
	rows, err := prepared.records("space", "project", sharedTestTime)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, row := range rows {
		row.SetError(nil)
		stored, ok := row.Data().(*m.SharedProjectQuery)
		if !ok {
			continue
		}
		count++
		doc := client.Collection("queries").Doc(stored.QueryID + fmt.Sprint(count))
		if _, err = doc.Set(ctx, stored); err != nil {
			t.Fatal(err)
		}
		snapshot, e := doc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var actual m.SharedProjectQuery
		if e = snapshot.DataTo(&actual); e != nil {
			t.Fatal(e)
		}
		if e = actual.Validate(); e != nil {
			t.Errorf("%s/%s: native codec invalidated query: %v; query=%v creation=%v revisionEqual=%v updated=%v", stored.FolderPath, stored.QueryID, e, actual.Query.Validate(), actual.Query.ValidateCreationMetadata(), actual.Revision == m.SharedProjectQueryRevision(actual.Query), actual.UpdatedAt)
		}
		if !reflect.DeepEqual(stored.Query, actual.Query) || stored.Revision != actual.Revision {
			t.Errorf("%s/%s: native codec changed immutable query semantics", stored.FolderPath, stored.QueryID)
		}
		receipt := m.SharedProjectQuerySaveReceipt{Version: 1, ActorID: "actor", SpaceID: "space", ProjectID: "project", OperationID: "operation", Kind: "query_save", RequestDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Result: dto.SaveQueryResponse{Query: stored.Query, Revision: stored.Revision}, CreatedAtUTC: sharedTestTime}
		receiptDoc := client.Collection("receipts").Doc(fmt.Sprint(count))
		if _, e = receiptDoc.Set(ctx, &receipt); e != nil {
			t.Fatal(e)
		}
		receiptSnapshot, e := receiptDoc.Get(ctx)
		if e != nil {
			t.Fatal(e)
		}
		var reloadedReceipt m.SharedProjectQuerySaveReceipt
		if e = receiptSnapshot.DataTo(&reloadedReceipt); e != nil {
			t.Fatal(e)
		}
		if e = reloadedReceipt.Validate(); e != nil || !reflect.DeepEqual(receipt.Result, reloadedReceipt.Result) {
			t.Errorf("%s/%s: native receipt cannot replay identical result: %v", stored.FolderPath, stored.QueryID, e)
		}
	}
	if count != 71 {
		t.Fatalf("native codec query count=%d, want70 pinned plus precision fixture", count)
	}
}

type numericQueryInputDB struct {
	dal.DB
	mutations int
}

func (db *numericQueryInputDB) RunReadwriteTransaction(context.Context, dal.RWTxWorker, ...dal.TransactionOption) error {
	db.mutations++
	return errors.New("request validation must refuse before storage")
}

func TestSharedQuerySaveStillRejectsNumericTypedStringBeforeStorage(t *testing.T) {
	for _, kind := range []string{"number", "integer", "bit"} {
		t.Run(kind, func(t *testing.T) {
			db := &numericQueryInputDB{}
			service := &SharedProjectService{db: db}
			request := sharedQuerySaveRequest("project", "numeric-input")
			request.Query.Parameters = datatug.Parameters{{ID: "amount", Type: kind, DefaultValue: "1"}}
			result, err := service.SaveSharedProjectQuery(context.Background(), "actor", "space", request)
			if !errors.Is(err, ErrSharedProjectQueryInvalid) || result != nil || db.mutations != 0 {
				t.Fatalf("unattested string input reached write boundary: result=%v err=%v mutations=%d", result, err, db.mutations)
			}
		})
	}
}

type queryActivityFirestoreCodecStore struct {
	pb.UnimplementedFirestoreServer
	mu   sync.Mutex
	docs map[string]*pb.Document
}

func (s *queryActivityFirestoreCodecStore) Commit(_ context.Context, request *pb.CommitRequest) (*pb.CommitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := timestamppb.Now()
	response := &pb.CommitResponse{CommitTime: now}
	for _, write := range request.Writes {
		update := write.GetUpdate()
		if update == nil {
			continue
		}
		document := proto.Clone(update).(*pb.Document)
		for _, value := range document.Fields {
			truncateFirestoreTimestampToMicros(value)
		}
		document.CreateTime, document.UpdateTime = now, now
		s.docs[document.Name] = document
		response.WriteResults = append(response.WriteResults, &pb.WriteResult{UpdateTime: now})
	}
	return response, nil
}

func (s *queryActivityFirestoreCodecStore) BatchGetDocuments(request *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range request.Documents {
		document := s.docs[name]
		if document == nil {
			continue
		}
		if err := stream.Send(&pb.BatchGetDocumentsResponse{
			Result: &pb.BatchGetDocumentsResponse_Found{Found: document}, ReadTime: timestamppb.Now(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func truncateFirestoreTimestampToMicros(value *pb.Value) {
	if timestamp := value.GetTimestampValue(); timestamp != nil {
		timestamp.Nanos = timestamp.Nanos / 1000 * 1000
	}
	if nested := value.GetMapValue(); nested != nil {
		for _, field := range nested.Fields {
			truncateFirestoreTimestampToMicros(field)
		}
	}
	if nested := value.GetArrayValue(); nested != nil {
		for _, item := range nested.Values {
			truncateFirestoreTimestampToMicros(item)
		}
	}
}

func newQueryActivityFirestoreCodecClient(t *testing.T) *firestore.Client {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	pb.RegisterFirestoreServer(server, &queryActivityFirestoreCodecStore{docs: make(map[string]*pb.Document)})
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() {
		server.Stop()
		_ = listener.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := firestore.NewClient(ctx, "query-activity-precision-test",
		option.WithoutAuthentication(),
		option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())),
		option.WithGRPCDialOption(grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() })),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func roundTripQueryActivityFirestoreValue(t *testing.T, client *firestore.Client, path string, value, destination any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	doc := client.Doc(path)
	if _, err := doc.Set(ctx, value); err != nil {
		t.Fatalf("Firestore SDK encode %s: %v", path, err)
	}
	snapshot, err := doc.Get(ctx)
	if err != nil {
		t.Fatalf("Firestore SDK read %s: %v", path, err)
	}
	if err := snapshot.DataTo(destination); err != nil {
		t.Fatalf("Firestore SDK decode %s: %v", path, err)
	}
}
