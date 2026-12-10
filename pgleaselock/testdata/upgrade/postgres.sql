
CREATE TABLE {{schema}}.custom_leases (
    name text NOT NULL,
    fence bigint NOT NULL,
    owner text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone,
    acquired_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    CONSTRAINT custom_leases_fence_check CHECK ((fence > 0))
);

CREATE TABLE {{schema}}.sqlb_migrations (
    owner text NOT NULL,
    name text NOT NULL,
    checksum text NOT NULL,
    applied_at text NOT NULL,
    seq bigint,
    kind text,
    generation bigint,
    effect text,
    detail text,
    applied_by text,
    state text
);

CREATE TABLE {{schema}}.ubgo_lock_leases (
    name text NOT NULL,
    fence bigint NOT NULL,
    owner text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone,
    acquired_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    CONSTRAINT ubgo_lock_leases_fence_check CHECK ((fence > 0))
);

CREATE TABLE {{app}}."Leases" (
    name text NOT NULL,
    fence bigint NOT NULL,
    owner text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone,
    acquired_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    CONSTRAINT "Leases_fence_check" CHECK ((fence > 0))
);

CREATE TABLE {{app}}.sqlb_migrations (
    owner text NOT NULL,
    name text NOT NULL,
    checksum text NOT NULL,
    applied_at text NOT NULL,
    seq bigint,
    kind text,
    generation bigint,
    effect text,
    detail text,
    applied_by text,
    state text
);

INSERT INTO {{schema}}.custom_leases VALUES ('released', 2, 'worker-1', NULL, '2026-12-10 09:28:04.124746+00', '2026-12-10 09:28:04.125206+00');
INSERT INTO {{schema}}.custom_leases VALUES ('held', 1, 'worker-1', '2126-11-16 09:28:04.125791+00', '2026-12-10 09:28:04.125791+00', '2026-12-10 09:28:04.125791+00');

INSERT INTO {{schema}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock', 'change/1', '6c36af92716f76696028ec83438888ce69af611b65b1442d0aaef5366d73e80c', '2026-12-10T09:28:04.091434171Z', 1, 'change', 1, 'additive', 'table "ubgo_lock_leases": create table, 6 columns', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', NULL);
INSERT INTO {{schema}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock', 'state/2', 'd1:40f8ccf534a1b7afd3a73c76c35c7ec4fb32121de23bf06e001243a92fa79679', '2026-12-10T09:28:04.092791058Z', 2, 'state', 1, NULL, 'state: 1 tables', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', 'sqlb-def 1
engine "postgres"
table "ubgo_lock_leases" primary_key ["name"]
table "ubgo_lock_leases" column "acquired_at" type "timestamp"
table "ubgo_lock_leases" column "expires_at" type "timestamp"
table "ubgo_lock_leases" column "expires_at" nullable true
table "ubgo_lock_leases" column "fence" type "bigint"
table "ubgo_lock_leases" column "name" type "text"
table "ubgo_lock_leases" column "owner" type "text"
table "ubgo_lock_leases" column "owner" default "''''"
table "ubgo_lock_leases" column "updated_at" type "timestamp"
table "ubgo_lock_leases" check "ubgo_lock_leases_fence_check" expr "\"fence\" > 0"
');
INSERT INTO {{schema}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock@custom_leases', 'change/3', 'd584cec26d52e26dc6d4914668865eaeed3e04f9daaf23790fb529e6f24d69b5', '2026-12-10T09:28:04.121126153Z', 3, 'change', 1, 'additive', 'table "custom_leases": create table, 6 columns', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', NULL);
INSERT INTO {{schema}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock@custom_leases', 'state/4', 'd1:f76e2d7063b8d9c694d8de37ae86480c95d55b8498df5d0edba6f7d7549f8fe5', '2026-12-10T09:28:04.122124922Z', 4, 'state', 1, NULL, 'state: 1 tables', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', 'sqlb-def 1
engine "postgres"
table "custom_leases" primary_key ["name"]
table "custom_leases" column "acquired_at" type "timestamp"
table "custom_leases" column "expires_at" type "timestamp"
table "custom_leases" column "expires_at" nullable true
table "custom_leases" column "fence" type "bigint"
table "custom_leases" column "name" type "text"
table "custom_leases" column "owner" type "text"
table "custom_leases" column "owner" default "''''"
table "custom_leases" column "updated_at" type "timestamp"
table "custom_leases" check "custom_leases_fence_check" expr "\"fence\" > 0"
');

INSERT INTO {{schema}}.ubgo_lock_leases VALUES ('released', 2, 'worker-1', NULL, '2026-12-10 09:28:04.095858+00', '2026-12-10 09:28:04.096294+00');
INSERT INTO {{schema}}.ubgo_lock_leases VALUES ('held', 1, 'worker-1', '2126-11-16 09:28:04.096944+00', '2026-12-10 09:28:04.096944+00', '2026-12-10 09:28:04.096944+00');

INSERT INTO {{app}}."Leases" VALUES ('released', 2, 'worker-1', NULL, '2026-12-10 09:28:04.156983+00', '2026-12-10 09:28:04.157339+00');
INSERT INTO {{app}}."Leases" VALUES ('held', 1, 'worker-1', '2126-11-16 09:28:04.158027+00', '2026-12-10 09:28:04.158027+00', '2026-12-10 09:28:04.158027+00');

INSERT INTO {{app}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock@{{app}}.Leases', 'change/1', '5b50a0b543f23530fe50fe725e0364d2ddc0eeae41899931d1e4d3548d695c71', '2026-12-10T09:28:04.152633991Z', 1, 'change', 1, 'additive', 'schema "{{app}}" table "Leases": create table, 6 columns', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', NULL);
INSERT INTO {{app}}.sqlb_migrations VALUES ('ubgo/lock/pgleaselock@{{app}}.Leases', 'state/2', 'd1:0a312bf78124a5229ef6b2f4094cda025d7bc63eb33c1d877abdaf019f9b58c3', '2026-12-10T09:28:04.154181781Z', 2, 'state', 1, NULL, 'state: 1 tables', 'github.com/ubgo/lock/pgleaselock/testdata/upgrade/gen@(devel)', 'sqlb-def 1
engine "postgres"
schema "{{app}}" table "Leases" primary_key ["name"]
schema "{{app}}" table "Leases" column "acquired_at" type "timestamp"
schema "{{app}}" table "Leases" column "expires_at" type "timestamp"
schema "{{app}}" table "Leases" column "expires_at" nullable true
schema "{{app}}" table "Leases" column "fence" type "bigint"
schema "{{app}}" table "Leases" column "name" type "text"
schema "{{app}}" table "Leases" column "owner" type "text"
schema "{{app}}" table "Leases" column "owner" default "''''"
schema "{{app}}" table "Leases" column "updated_at" type "timestamp"
schema "{{app}}" table "Leases" check "Leases_fence_check" expr "\"fence\" > 0"
');

ALTER TABLE ONLY {{schema}}.custom_leases
    ADD CONSTRAINT custom_leases_pkey PRIMARY KEY (name);

ALTER TABLE ONLY {{schema}}.sqlb_migrations
    ADD CONSTRAINT sqlb_migrations_pkey PRIMARY KEY (owner, name);

ALTER TABLE ONLY {{schema}}.ubgo_lock_leases
    ADD CONSTRAINT ubgo_lock_leases_pkey PRIMARY KEY (name);

ALTER TABLE ONLY {{app}}."Leases"
    ADD CONSTRAINT "Leases_pkey" PRIMARY KEY (name);

ALTER TABLE ONLY {{app}}.sqlb_migrations
    ADD CONSTRAINT sqlb_migrations_pkey PRIMARY KEY (owner, name);

