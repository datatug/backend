package quicksearch4datatug

import (
	"cloud.google.com/go/firestore"
	pb "cloud.google.com/go/firestore/apiv1/firestorepb"
	"context"
	"encoding/json"
	"errors"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	grpcstatus "google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

type lifecycleFirestoreServer struct {
	pb.UnimplementedFirestoreServer
	mu      sync.Mutex
	docs    map[string]*pb.Document
	readErr error
}

func (s *lifecycleFirestoreServer) BeginTransaction(context.Context, *pb.BeginTransactionRequest) (*pb.BeginTransactionResponse, error) {
	return &pb.BeginTransactionResponse{Transaction: []byte("tx")}, nil
}
func (s *lifecycleFirestoreServer) Rollback(context.Context, *pb.RollbackRequest) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}
func (s *lifecycleFirestoreServer) BatchGetDocuments(req *pb.BatchGetDocumentsRequest, stream pb.Firestore_BatchGetDocumentsServer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return s.readErr
	}
	for _, name := range req.Documents {
		result := &pb.BatchGetDocumentsResponse{ReadTime: timestamppb.Now()}
		if doc := s.docs[name]; doc != nil {
			result.Result = &pb.BatchGetDocumentsResponse_Found{Found: doc}
		} else {
			result.Result = &pb.BatchGetDocumentsResponse_Missing{Missing: name}
		}
		if err := stream.Send(result); err != nil {
			return err
		}
	}
	return nil
}
func (s *lifecycleFirestoreServer) Commit(_ context.Context, req *pb.CommitRequest) (*pb.CommitResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := timestamppb.Now()
	response := &pb.CommitResponse{CommitTime: now}
	for _, write := range req.Writes {
		doc := write.GetUpdate()
		doc.CreateTime, doc.UpdateTime = now, now
		s.docs[doc.Name] = doc
		response.WriteResults = append(response.WriteResults, &pb.WriteResult{UpdateTime: now})
	}
	return response, nil
}
func firestoreFixture(t *testing.T) (FirestoreStore, *lifecycleFirestoreServer) {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	fake := &lifecycleFirestoreServer{docs: map[string]*pb.Document{}}
	pb.RegisterFirestoreServer(server, fake)
	go func() { _ = server.Serve(listener) }()
	client, err := firestore.NewClient(context.Background(), "search-state-test", option.WithoutAuthentication(), option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())), option.WithGRPCDialOption(grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() })))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); server.Stop(); _ = listener.Close() })
	return FirestoreStore{Client: client}, fake
}
func TestQuickSearchFirestoreStorePersistsRecoveryStateAndFailsClosed(t *testing.T) {
	ctx := context.Background()
	nilStore := FirestoreStore{}
	if _, err := nilStore.Read(ctx, "scope"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err := nilStore.Update(ctx, "scope", func(*State) error { return nil }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	store, server := firestoreFixture(t)
	if st, err := store.Read(ctx, "scope"); err != nil || st.Lease != "" {
		t.Fatal(st, err)
	}
	if err := store.Update(ctx, "scope", func(st *State) error { st.Lease = "old-writer"; st.Collections = []string{"candidate"}; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(ctx, "scope", func(st *State) error { st.Generation++; return nil }); err != nil {
		t.Fatal(err)
	}
	st, err := store.Read(ctx, "scope")
	if err != nil || st.Generation != 1 || st.Lease != "old-writer" {
		t.Fatal(st, err)
	}
	if err = store.Update(ctx, "scope", func(*State) error { return ErrConflict }); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err = store.Update(ctx, "scope", func(st *State) error { st.ConsentAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC); return nil }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	server.mu.Lock()
	for _, doc := range server.docs {
		doc.Fields["state"] = &pb.Value{ValueType: &pb.Value_BytesValue{BytesValue: []byte("broken")}}
	}
	server.mu.Unlock()
	if _, err = store.Read(ctx, "scope"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err = store.Update(ctx, "scope", func(*State) error { return nil }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	server.mu.Lock()
	server.readErr = grpcstatus.Error(codes.PermissionDenied, "denied")
	server.mu.Unlock()
	if _, err = store.Read(ctx, "scope"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if err = store.Update(ctx, "scope", func(*State) error { return nil }); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err = decodeState(map[string]any{"state": "wrong-type"}); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

// Exercise the real SDK transport: only the extension parent may supply state.
func TestQuickSearchFirestoreExtensionIsolationAndNoLegacyFallback(t *testing.T) {
	ctx := context.Background()
	store, server := firestoreFixture(t)
	prefix := "projects/search-state-test/databases/(default)/documents/"
	state, _ := json.Marshal(State{Lease: "decoy"})
	for _, path := range []string{"datatugProjectQuickSearch/same", "projectQuickSearch/same", "ext/foreign/projectQuickSearch/same", "spaces/S1/ext/datatug/projectQuickSearch/same"} {
		name := prefix + path
		server.docs[name] = &pb.Document{Name: name, Fields: map[string]*pb.Value{"state": {ValueType: &pb.Value_BytesValue{BytesValue: state}}}}
	}
	if got, err := store.Read(ctx, "same"); err != nil || got.Lease != "" {
		t.Fatal(got, err)
	}
	if err := store.UpdateMany(ctx, []string{"same", "second"}, func(states map[string]*State) error {
		if states["same"].Lease != "" {
			t.Fatal("transaction read a decoy")
		}
		states["same"].Lease = "canonical"
		states["second"].Generation = 7
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := store.Read(ctx, "same")
	if err != nil || got.Lease != "canonical" {
		t.Fatal(got, err)
	}
	second, err := store.Read(ctx, "second")
	if err != nil || second.Generation != 7 {
		t.Fatal(second, err)
	}
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.docs) != 6 {
		t.Fatal("unexpected write location", len(server.docs))
	}
	for name, doc := range server.docs {
		if strings.HasPrefix(name, prefix+"ext/datatug/projectQuickSearch/") {
			continue
		}
		if string(doc.Fields["state"].GetBytesValue()) != string(state) {
			t.Fatal("decoy changed", name)
		}
	}
}
