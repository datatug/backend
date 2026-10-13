#!/usr/bin/env python3
"""Regenerate the small, wholly synthetic Detective invoice/CRM snapshots."""

from pathlib import Path
import sqlite3

HERE = Path(__file__).resolve().parent


def create(name, ddl, rows, post=()):
    target = HERE / name
    target.unlink(missing_ok=True)
    db = sqlite3.connect(target)
    try:
        for statement in ddl:
            db.execute(statement)
        for table, values in rows.items():
            db.executemany(
                f"INSERT INTO {table} VALUES ({','.join('?' for _ in values[0])})",
                values,
            )

        for statement in post:
            db.execute(statement)
        db.commit()
        db.execute("VACUUM")
    finally:
        db.close()


create(
    "invoices-db.sqlite",
    [
        "CREATE TABLE Invoice (invoice_id INTEGER PRIMARY KEY, customer_id INTEGER, total NUMERIC, id TEXT NOT NULL UNIQUE)",
        "CREATE TABLE InvoiceLine (line_id INTEGER PRIMARY KEY, invoice_id INTEGER, amount NUMERIC, id TEXT NOT NULL UNIQUE)",
    ],
    {
        "Invoice": [(i, i, None if i == 10 else 12 if i == 7 else 10, str(i)) for i in range(1, 11)],
        "InvoiceLine": [(i * 10 + offset, i, 5, str(i * 10 + offset)) for i in range(1, 11) for offset in (0, 1)],
    },
    [
        "CREATE TABLE InvoiceDetail AS SELECT CAST(i.invoice_id AS TEXT) AS id, i.invoice_id, i.customer_id, i.total AS invoice_total, (SELECT SUM(l.amount) FROM InvoiceLine l WHERE l.invoice_id=i.invoice_id) AS line_total FROM Invoice i",
        "CREATE UNIQUE INDEX invoice_detail_id ON InvoiceDetail(id)",
    ],
)

create(
    "crm.sqlite",
    ["CREATE TABLE Customer (customer_id INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE)"],
    {"Customer": [(i, str(i)) for i in range(1, 11) if i != 9]},
)
