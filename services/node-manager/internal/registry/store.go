package registry

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/moduverdan/moduverdan/services/node-manager/internal/sshhost"
)

//go:embed migrations/001_registry.sql
var initialMigration string

//go:embed migrations/002_host_keys.sql
var hostKeysMigration string

//go:embed migrations/003_node_reports.sql
var nodeReportsMigration string

//go:embed migrations/004_enrollment_jobs.sql
var enrollmentJobsMigration string

//go:embed migrations/005_decommission.sql
var decommissionMigration string

//go:embed migrations/006_drop_zone.sql
var dropZoneMigration string

//go:embed migrations/007_drain_jobs.sql
var drainJobsMigration string

var ErrConflict = errors.New("node name is already registered")
var ErrReplay = errors.New("delegation was already used")
var ErrNotFound = errors.New("node not found")
var ErrAddressNotConfigured = errors.New("selected node address is not configured")
var ErrHostKeyNotConfirmed = errors.New("node host key has not been confirmed")

type Store struct{ pool *pgxpool.Pool }

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("node registry database URL is required")
	}
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("create node registry pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to node registry: %w", err)
	}
	store := &Store{pool: pool}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) Close() { s.pool.Close() }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

func rollback(ctx context.Context, tx pgx.Tx) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = tx.Rollback(cleanup)
}

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin node registry migration: %w", err)
	}
	defer rollback(ctx, tx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1297040469, 1)`); err != nil {
		return fmt.Errorf("lock node registry migration: %w", err)
	}
	if _, err := tx.Exec(ctx, `CREATE TABLE IF NOT EXISTS node_manager.schema_migrations
		(version INTEGER PRIMARY KEY, checksum TEXT NOT NULL, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("prepare node registry migration history: %w", err)
	}
	for i, migration := range []string{initialMigration, hostKeysMigration, nodeReportsMigration, enrollmentJobsMigration, decommissionMigration, dropZoneMigration, drainJobsMigration} {
		version := i + 1
		sum := sha256.Sum256([]byte(migration))
		checksum := hex.EncodeToString(sum[:])
		var applied string
		err = tx.QueryRow(ctx, `SELECT checksum FROM node_manager.schema_migrations WHERE version=$1`, version).Scan(&applied)
		switch {
		case err == nil && applied != checksum:
			return errors.New("node registry migration was modified after application")
		case err == nil:
		case errors.Is(err, pgx.ErrNoRows):
			if _, err := tx.Exec(ctx, migration); err != nil {
				return fmt.Errorf("apply node registry migration %d: %w", version, err)
			}
			if _, err := tx.Exec(ctx, `INSERT INTO node_manager.schema_migrations(version, checksum) VALUES ($1,$2)`, version, checksum); err != nil {
				return fmt.Errorf("record node registry migration: %w", err)
			}
		default:
			return fmt.Errorf("read node registry migration: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit node registry migration: %w", err)
	}
	return nil
}

// Register atomically writes metadata and its audit record. It never accepts a
// credential, resolves a host, or changes a host.
func (s *Store) Register(ctx context.Context, actor, nonce string, input Input) (Node, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 {
		return Node{}, errors.New("authenticated actor is required")
	}
	if !validID(nonce) {
		return Node{}, errors.New("valid delegation nonce is required")
	}
	if err := input.Validate(); err != nil {
		return Node{}, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return Node{}, fmt.Errorf("generate node ID: %w", err)
	}
	id := hex.EncodeToString(random[:])
	if input.Labels == nil {
		input.Labels = map[string]string{}
	} else {
		input.Labels = maps.Clone(input.Labels)
	}
	labels, err := json.Marshal(input.Labels)
	if err != nil {
		return Node{}, fmt.Errorf("encode node labels: %w", err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, fmt.Errorf("begin node registration: %w", err)
	}
	defer rollback(ctx, tx)
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, ErrReplay
		}
		return Node{}, fmt.Errorf("consume node registration delegation: %w", err)
	}
	node := Node{ID: id, Input: input, CreatedBy: actor, State: "registered"}
	err = tx.QueryRow(ctx, `
		INSERT INTO node_manager.nodes
			(id, name, internal_address, external_address, ssh_port, role, labels, state, created_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,'registered',$8)
		RETURNING created_at
	`, id, input.Name, input.InternalAddress, input.ExternalAddress, input.SSHPort, input.Role, labels, actor).Scan(&node.CreatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == "nodes_name_key" {
			return Node{}, ErrConflict
		}
		return Node{}, fmt.Errorf("register node: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor, action, target, outcome)
		VALUES ($1,'node.register',$2,'success')`, actor, id); err != nil {
		return Node{}, fmt.Errorf("audit node registration: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, fmt.Errorf("commit node registration: %w", err)
	}
	return node, nil
}

// RecordAudit stores no request body or credential material.
func (s *Store) RecordAudit(ctx context.Context, actor, action, outcome string) error {
	if !validAuditEvent(actor, action, outcome) {
		return errors.New("invalid node audit event")
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO node_manager.audit_log(actor, action, target, outcome) VALUES ($1,$2,'',$3)`,
		actor, action, outcome); err != nil {
		return fmt.Errorf("audit node operation: %w", err)
	}
	return nil
}

// validAuditEvent lists every action that the API records without a target.
// A missing action here makes the request fail with "audit unavailable".
func validAuditEvent(actor, action, outcome string) bool {
	if actor == "" || len(actor) > 256 {
		return false
	}
	switch action {
	case "node.register", "node.list", "node.observe-host-key", "node.confirm-host-key",
		"node.preflight", "node.approve", "node.enroll", "node.enrollment.read",
		"node.monitor", "node.cordon", "node.uncordon", "node.drain", "node.decommission":
	default:
		return false
	}
	return outcome == "denied" || outcome == "rejected" || outcome == "failed" || outcome == "success"
}

type HostKey struct {
	NodeID      string    `json:"nodeId"`
	AddressType string    `json:"address"`
	Fingerprint string    `json:"fingerprint"`
	ConfirmedBy string    `json:"confirmedBy"`
	ConfirmedAt time.Time `json:"confirmedAt"`
}

// ConfirmHostKey records an administrator's independent trust decision. It
// does not use or trust a fingerprint returned by the observation endpoint.
func (s *Store) ConfirmHostKey(ctx context.Context, actor, nonce, id, address, fingerprint string) (HostKey, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) ||
		(address != "internal" && address != "external") || !sshhost.ValidFingerprint(fingerprint) {
		return HostKey{}, errors.New("invalid host-key confirmation")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return HostKey{}, fmt.Errorf("begin host-key confirmation: %w", err)
	}
	defer rollback(ctx, tx)
	var external string
	err = tx.QueryRow(ctx, `SELECT external_address FROM node_manager.nodes WHERE id=$1 FOR UPDATE`, id).Scan(&external)
	if errors.Is(err, pgx.ErrNoRows) {
		return HostKey{}, ErrNotFound
	}
	if err != nil {
		return HostKey{}, fmt.Errorf("read node for host-key confirmation: %w", err)
	}
	if address == "external" && external == "" {
		return HostKey{}, ErrAddressNotConfigured
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return HostKey{}, ErrReplay
		}
		return HostKey{}, fmt.Errorf("consume host-key confirmation delegation: %w", err)
	}
	confirmed := HostKey{NodeID: id, AddressType: address, Fingerprint: fingerprint, ConfirmedBy: actor}
	err = tx.QueryRow(ctx, `INSERT INTO node_manager.host_keys(node_id,address_type,fingerprint,confirmed_by)
		VALUES ($1,$2,$3,$4)
		ON CONFLICT (node_id,address_type) DO UPDATE SET fingerprint=EXCLUDED.fingerprint,
			confirmed_by=EXCLUDED.confirmed_by, confirmed_at=now()
		RETURNING confirmed_at`, id, address, fingerprint, actor).Scan(&confirmed.ConfirmedAt)
	if err != nil {
		return HostKey{}, fmt.Errorf("confirm node host key: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome,details)
		VALUES ($1,'node.confirm-host-key',$2,'success',jsonb_build_object('addressType',$3::text,'fingerprint',$4::text))`,
		actor, id, address, fingerprint); err != nil {
		return HostKey{}, fmt.Errorf("audit host-key confirmation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return HostKey{}, fmt.Errorf("commit host-key confirmation: %w", err)
	}
	return confirmed, nil
}

func validID(value string) bool {
	if len(value) != 32 || strings.ToLower(value) != value {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

// BeginHostKeyObservation consumes the delegation and audits the network
// operation before any SSH connection is attempted.
func (s *Store) BeginHostKeyObservation(ctx context.Context, actor, nonce, id string) (Node, error) {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(nonce) || !validID(id) {
		return Node{}, errors.New("invalid host-key observation")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Node{}, fmt.Errorf("begin host-key observation: %w", err)
	}
	defer rollback(ctx, tx)
	var node Node
	var labels []byte
	err = tx.QueryRow(ctx, `SELECT id,name,internal_address,external_address,ssh_port,role,labels,state,created_by,created_at
		FROM node_manager.nodes WHERE id=$1`, id).Scan(&node.ID, &node.Name, &node.InternalAddress, &node.ExternalAddress,
		&node.SSHPort, &node.Role, &labels, &node.State, &node.CreatedBy, &node.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, ErrNotFound
	}
	if err != nil {
		return Node{}, fmt.Errorf("read node for host-key observation: %w", err)
	}
	if err := json.Unmarshal(labels, &node.Labels); err != nil {
		return Node{}, fmt.Errorf("decode node labels: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.consumed_delegations(nonce) VALUES ($1)`, nonce); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return Node{}, ErrReplay
		}
		return Node{}, fmt.Errorf("consume host-key delegation: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome)
		VALUES ($1,'node.observe-host-key',$2,'started')`, actor, id); err != nil {
		return Node{}, fmt.Errorf("audit host-key observation: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Node{}, fmt.Errorf("commit host-key observation: %w", err)
	}
	return node, nil
}

func (s *Store) CompleteHostKeyObservation(ctx context.Context, actor, id, outcome string) error {
	if strings.TrimSpace(actor) == "" || len(actor) > 256 || !validID(id) || (outcome != "success" && outcome != "failed") {
		return errors.New("invalid host-key observation outcome")
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO node_manager.audit_log(actor,action,target,outcome)
		VALUES ($1,'node.observe-host-key',$2,$3)`, actor, id, outcome); err != nil {
		return fmt.Errorf("audit host-key observation outcome: %w", err)
	}
	return nil
}

func (s *Store) List(ctx context.Context, afterID string, limit int) ([]Node, error) {
	if limit < 1 || limit > 200 {
		return nil, errors.New("node list limit must be between 1 and 200")
	}
	if afterID != "" {
		if len(afterID) != 32 || strings.ToLower(afterID) != afterID {
			return nil, errors.New("invalid node list cursor")
		}
		if _, err := hex.DecodeString(afterID); err != nil {
			return nil, errors.New("invalid node list cursor")
		}
	}
	rows, err := s.pool.Query(ctx, `SELECT id,name,internal_address,external_address,ssh_port,role,labels,state,created_by,created_at
		FROM node_manager.nodes WHERE id > $1 ORDER BY id LIMIT $2`, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("list nodes: %w", err)
	}
	defer rows.Close()
	nodes := []Node{}
	for rows.Next() {
		var node Node
		var labels []byte
		if err := rows.Scan(&node.ID, &node.Name, &node.InternalAddress, &node.ExternalAddress, &node.SSHPort,
			&node.Role, &labels, &node.State, &node.CreatedBy, &node.CreatedAt); err != nil {
			return nil, fmt.Errorf("read node: %w", err)
		}
		if err := json.Unmarshal(labels, &node.Labels); err != nil {
			return nil, fmt.Errorf("decode node labels: %w", err)
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate nodes: %w", err)
	}
	return nodes, nil
}
