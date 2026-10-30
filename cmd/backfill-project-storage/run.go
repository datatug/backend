//go:build backfill

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"cloud.google.com/go/firestore"
	"github.com/datatug/backend/backfill4datatug"
	"google.golang.org/api/iterator"
)

func init() { run = runBackfill }

func runBackfill() error {
	projectID := flag.String("project", "", "Firebase project ID")
	apply := flag.Bool("apply", false, "write the changes; the default is a dry run")
	flag.Parse()
	if *projectID == "" {
		return errors.New("-project is required")
	}
	ctx := context.Background()
	client, err := firestore.NewClient(ctx, *projectID)
	if err != nil {
		return err
	}
	defer client.Close()
	records, err := backfillRecords(ctx, client, *apply)
	if err != nil {
		return err
	}
	briefs, err := backfillBriefs(ctx, client, *apply)
	if err != nil {
		return err
	}
	fmt.Printf("apply=%v project records=%d briefs=%d\n", *apply, records, briefs)
	return nil
}

func backfillRecords(ctx context.Context, client *firestore.Client, apply bool) (int, error) {
	count := 0
	docs := client.CollectionGroup("projects").Documents(ctx)
	defer docs.Stop()
	for {
		doc, err := docs.Next()
		if err == iterator.Done {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		if !strings.HasSuffix(doc.Ref.Parent.Path, "/ext/datatug/projects") {
			continue
		}
		storage := backfill4datatug.ProjectStorage(doc.Data())
		if storage == "" {
			continue
		}
		count++
		fmt.Println(doc.Ref.Path, "storage =", storage)
		if apply {
			// The precondition keeps a write that raced this read from being overwritten.
			if _, err = doc.Ref.Update(ctx, []firestore.Update{{Path: "storage", Value: storage}},
				firestore.LastUpdateTime(doc.UpdateTime)); err != nil {
				return count, err
			}
		}
	}
}

func backfillBriefs(ctx context.Context, client *firestore.Client, apply bool) (int, error) {
	count := 0
	docs := client.CollectionGroup("ext").Documents(ctx)
	defer docs.Stop()
	for {
		doc, err := docs.Next()
		if err == iterator.Done {
			return count, nil
		}
		if err != nil {
			return count, err
		}
		if doc.Ref.ID != "datatug" || !strings.Contains(doc.Ref.Path, "/users/") {
			continue
		}
		missing := backfill4datatug.BriefStorage(doc.Data())
		if len(missing) == 0 {
			continue
		}
		updates := make([]firestore.Update, 0, len(missing))
		for brief, storage := range missing {
			count++
			fmt.Println(doc.Ref.Path, brief[0], brief[1], "storage =", storage)
			updates = append(updates, firestore.Update{
				FieldPath: firestore.FieldPath{"stores", brief[0], "projects", brief[1], "storage"},
				Value:     storage,
			})
		}
		if apply {
			if _, err = doc.Ref.Update(ctx, updates, firestore.LastUpdateTime(doc.UpdateTime)); err != nil {
				return count, err
			}
		}
	}
}
