create index if not exists pdf_export_history_agent_id_uploaded_at_index
  on media_exporter.pdf_export_history (agent_id, uploaded_at);

create table if not exists media_exporter.export_job
(
    id               bigserial primary key,
    dc               bigint      not null,
    created_by       bigint      not null,
    type             text        not null,
    format           text        not null,
    separator        text        not null default '',
    params           jsonb       not null default '{}',
    token            text,
    status           text        not null,
    next_page        integer     not null default 1,
    processed        bigint      not null default 0,
    cancel_requested boolean     not null default false,
    error_id         text,
    error_message    text,
    created_at       timestamptz not null default now(),
    updated_at       timestamptz not null default now(),
    paused_at        timestamptz,
    completed_at     timestamptz,
    locked_until     timestamptz
);

create unique index if not exists export_job_active_uindex
  on media_exporter.export_job (dc, created_by, type)
  where status in ('in_progress', 'paused');

create index if not exists export_job_in_progress_locked_until_index
  on media_exporter.export_job (locked_until)
  where status = 'in_progress';

create index if not exists export_job_paused_at_index
  on media_exporter.export_job (paused_at)
  where status = 'paused';

create index if not exists export_job_completed_at_index
  on media_exporter.export_job (completed_at)
  where status = 'completed';

create table if not exists media_exporter.export_job_part
(
    job_id bigint  not null references media_exporter.export_job (id) on delete cascade,
    n      integer not null,
    data   bytea   not null,
    primary key (job_id, n)
);
