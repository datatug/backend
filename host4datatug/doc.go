// Copyright 2026 Sneat.co

// Package host4datatug holds the host adapters DataTug's checkout and project
// routes share across hosts: the verified-caller authenticators, the verified
// first-sign-in bootstrap, the personal-account and owner ports, the project
// contact and usage-actor ports and the reviewed plan settings. They bind the
// DataTug domain's narrow ports to Sneat Core, so a library cannot import a
// service repository and every host imports the same implementation.
package host4datatug
