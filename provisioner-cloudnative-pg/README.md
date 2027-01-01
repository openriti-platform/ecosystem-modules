# CloudNativePG Provisioner for OpenRiti

This module gives developers a PostgreSQL database that runs inside your own Kubernetes cluster. It uses [CloudNativePG](https://cloudnative-pg.io/), an operator that handles failover, backups and upgrades.

Use it when a managed cloud database is not an option, for example on-premises. If your databases should live in AWS, Azure or Google Cloud, use [`provisioner-crossplane`](../provisioner-crossplane) instead.

## What you get

- A primary and two standbys by default. If the primary fails, a standby takes over and the address your application uses stays the same.
- TLS on every connection. Connections without it are refused, unless you turn that off.
- Backups to S3-compatible storage, and a restore that developers can request themselves.
- The database is kept when its binding is deleted, unless you choose otherwise.
- Credentials stay in a Secret on the data plane and never reach the control plane.

## How it works

```mermaid
flowchart TB
  subgraph cp["Control plane"]
    res["Resource and ResourceReleaseBinding"]
  end
  subgraph dp["Data plane, in the project's namespace"]
    cluster["Cluster"]
    pg[("PostgreSQL<br/>primary and standbys")]
    secret["Secret with credentials"]
    app["Your application"]
  end
  s3[("S3-compatible storage")]

  res -->|OpenRiti creates| cluster
  cluster -->|CloudNativePG runs| pg
  cluster --> secret
  secret --> app
  app -->|TLS| pg
  pg -->|backups| s3
```

| File | What it is | Apply on |
| :--- | :--------- | :------- |
| [`resource-type.yaml`](resource-type.yaml) | The `postgres-cloudnative-pg` ClusterResourceType | Control plane |
| [`cluster-agent-cloudnative-pg-rbac.yaml`](cluster-agent-cloudnative-pg-rbac.yaml) | Lets the data-plane agent manage the database objects | Every data plane |
| [`samples/`](samples) | A database, its bindings, a restore and a Workload | Control plane |

In a single-cluster setup, such as the k3d quick start, everything goes on the same cluster.

## Install

Steps 1 to 4 run on the cluster with the OpenRiti **data plane**. Step 5 runs on the **control plane**.

### 1. Install CloudNativePG

```bash
helm repo add cnpg https://cloudnative-pg.github.io/charts
helm repo update cnpg

helm upgrade --install cnpg cnpg/cloudnative-pg \
  --namespace cnpg-system --create-namespace \
  --version 0.30.0 --wait
```

### 2. Install the backup plugin

The plugin needs [cert-manager](https://cert-manager.io/), which OpenRiti already uses. It must be in the same namespace as CloudNativePG.

```bash
helm upgrade --install plugin-barman-cloud cnpg/plugin-barman-cloud \
  --namespace cnpg-system \
  --version 0.9.0 --wait
```

You can skip this step if no database will use `backup` or `restore`.

### 3. Add the PostgreSQL images

The ResourceType does not name an image. It asks for a major version, and a catalog on the data plane says which image that is:

```bash
kubectl apply -f https://raw.githubusercontent.com/cloudnative-pg/artifacts/main/image-catalogs/catalog-standard-trixie.yaml
```

CloudNativePG updates this file often. Keep a copy in your own repository, so that every data plane runs the same images. Applying a newer copy is how you roll out PostgreSQL patch releases. It restarts every database that uses the catalog, so pick a quiet time.

If your cluster cannot reach `ghcr.io`, copy the images to your own registry and edit the addresses in the file. Keep the catalog's name, `postgresql-standard-trixie`.

### 4. Grant the data-plane agent access

```bash
kubectl apply -f cluster-agent-cloudnative-pg-rbac.yaml
```

Without this, the binding reports `ResourceApplyFailed` with a "forbidden" message.

### 5. Add the ResourceType

```bash
kubectl apply -f resource-type.yaml
```

## Create a database

The samples use a project called `shop`. Change `projectName` to one of yours, and wait until the project is deployed to the environment.

```bash
kubectl apply -f samples/resource.yaml
kubectl apply -f samples/resource-release-binding-development.yaml
```

Nothing runs yet. The binding has to be pointed at a release of the Resource:

```bash
kubectl wait --for=jsonpath='{.status.latestRelease.name}' --timeout=1m resource/orders-db
release=$(kubectl get resource orders-db -o jsonpath='{.status.latestRelease.name}')
kubectl patch resourcereleasebinding orders-db-development --type=merge \
  -p "{\"spec\":{\"resourceRelease\":\"$release\"}}"

kubectl wait --for=condition=Ready --timeout=10m resourcereleasebinding/orders-db-development
```

Then use it from a Workload, as in [`samples/workload.yaml`](samples/workload.yaml):

```yaml
spec:
  dependencies:
    resources:
      - ref: orders-db
        envBindings:
          host: DB_HOST
          port: DB_PORT
          database: DB_NAME
          username: DB_USER
          password: DB_PASSWORD
```

## Parameters

Set on the Resource. They are the same in every environment.

| Parameter | Default | Description |
| :-------- | :------ | :---------- |
| `database` | `appdb` | Name of the application database. Set it once; it cannot be renamed later |
| `version` | `"18"` | PostgreSQL major version, `"15"` to `"19"`. See [Upgrade PostgreSQL](#upgrade-postgresql) |
| `initSQL` | empty | SQL that runs once, when the database is first created |

The application user, `app`, owns the tables that `initSQL` creates. The script itself starts from a superuser session, though, so it can do anything inside that database server. Only let people write `initSQL` if you would trust them as its administrator.

Some extensions, such as `pageinspect`, can only be created by a superuser. Put `RESET ROLE;` before the `CREATE EXTENSION` line and `SET ROLE app;` after it.

`pg_stat_statements` is different. CloudNativePG adds and removes it by itself, so creating it in `initSQL` does not last. Turn it on with a setting in `postgresParameters` instead, such as `pg_stat_statements.track: top`.

## Per-environment settings

Set on the `ResourceReleaseBinding`, under `resourceTypeEnvironmentConfigs`.

| Setting | Default | Description |
| :------ | :------ | :---------- |
| `instances` | `3` | One primary plus standbys, up to 9 |
| `cpu` | `500m` | CPU request for each instance |
| `memory` | `1Gi` | Memory request and limit for each instance |
| `storageSize` | `10Gi` | Volume size for each instance. It can grow if the StorageClass allows it, but never shrink |
| `storageClassName` | cluster default | StorageClass for the volumes |
| `requireTLS` | `true` | Refuse connections without TLS |
| `postgresParameters` | empty | PostgreSQL settings, such as `max_connections: "200"` |
| `objectStore` | none | Where backups are kept. See [Backups](#backups) |
| `backup` | none | Turns backups on. Needs `objectStore` |
| `restore` | none | Creates the database from a backup. Needs `objectStore`. See [Restore](#restore) |

**Check the spelling.** OpenRiti 1.4.0-m.4 does not validate these settings. A misspelled name, such as `backups` instead of `backup`, is ignored without an error.

**How many instances?** With three or more, a commit waits until one standby also has it, and a standby only takes over if it is known to have every committed change. The cost is slower writes. Writes also stop if no standby is left, and if the primary and a standby fail together, failover waits for one of them to come back. With two, commits do not wait, so a failover can lose the last few transactions. Use one for development only: there is no failover, and a node drain takes the database offline.

**How long does a failover take?** These are single runs on a small four-node test cluster, with constant writes. No committed row was lost in any of them.

| What happened | Writes stopped for |
| :------------ | :----------------- |
| The primary's node was drained | 14 seconds |
| The primary's pod was killed | 7 and 25 seconds, in two runs on one node |
| The primary's node was lost | 87 seconds |

A lost node takes longer because Kubernetes needs time to notice it. Your application has to reconnect and retry in each case.

**Watch the number of ready instances.** `Ready` on the binding is not a health alarm. In a test that stopped the primary and a standby together, the database was down but the binding still said `Ready`. Alert when `.status.readyInstances` on the `Cluster` is lower than `.spec.instances`.

**Deleting a database.** The ResourceType sets `retainPolicy: Retain`. Deleting the binding then leaves the database running, and the binding waits in `Terminating` with the reason `RetainHold`. When you no longer need the data, set `retainPolicy: Delete` on the binding to finish the job. The development sample starts with `Delete`, so its database and volumes go as soon as the binding does.

> [!WARNING]
> Removing the finalizer from a binding in `RetainHold` also deletes the database and its volumes, within seconds. It is not a way to detach the database and keep it.

## Outputs

The names match the built-in `postgres` type, so a Workload can switch without new bindings. The demo-only `adminURL` and `adminPassword` are not here, and `caCert` is new.

| Output | Description |
| :----- | :---------- |
| `host` | Address that always points at the primary |
| `port` | `5432` |
| `database` | Database name |
| `username` | `app` |
| `password` | Generated by CloudNativePG |
| `url` | Full connection URL |
| `caCert` | Certificate authority, for clients that check the server's certificate |

`url` does not set `sslmode`, so the client's own default applies. Clients based on `libpq` use TLS on their own. Some others, such as `node-postgres`, do not, and need TLS turned on in their settings.

To check the server's certificate as well, mount `caCert` as a file and tell the client where it is. Clients based on `libpq` read both settings from environment variables:

```yaml
spec:
  container:
    env:
      - key: PGSSLMODE
        value: verify-full
      - key: PGSSLROOTCERT
        value: /etc/postgres/ca
  dependencies:
    resources:
      - ref: orders-db
        envBindings:
          url: DATABASE_URL
        fileBindings:
          caCert: /etc/postgres/ca
```

Other clients need the same two settings in their own configuration.

## Backups

Put the storage credentials in the secret store that your data plane uses, under one key with the properties `accessKeyId` and `secretAccessKey`. With the OpenBao from the k3d quick start:

```bash
bao kv put secret/postgres-backup-s3 accessKeyId=<id> secretAccessKey=<secret>
```

Then turn backups on in the binding, as in [`samples/resource-release-binding-production.yaml`](samples/resource-release-binding-production.yaml):

```yaml
spec:
  resourceTypeEnvironmentConfigs:
    objectStore:
      destinationPath: s3://postgres-backups/openriti
      endpointURL: https://s3.example.com   # leave out for AWS S3
      credentialsKey: postgres-backup-s3
    backup:
      schedule: "0 0 2 * * *"
      retention: 30d
```

`schedule` has six fields, and the first is seconds. Between full backups, PostgreSQL also sends its change log to the bucket, at least every five minutes while there are changes. That is what lets you restore to a point in time. If the whole cluster is lost, up to about five minutes of changes can be missing.

**New database:** the first full backup starts by itself.

**Existing database:** turning backups on restarts the instances. The first full backup usually fails, because it starts before the restart is done, and it is not tried again until the next scheduled time. [Take a backup by hand](#take-a-backup-by-hand) once the database is ready again.

Each database gets a folder named `<namespace>.<project>.<environment>.<resource>.pg<version>`. If several control planes share a bucket, give each its own `destinationPath`.

If you delete a database and create a new one with the same name, its backups fail while the old folder is still there. The plugin will not write over another database's backups. Move or delete the old folder, or pick a new name.

The binding's `Ready` condition does not cover backups. Check them on the data plane, and alert on them:

```bash
kubectl get cluster.postgresql.cnpg.io,backup.postgresql.cnpg.io -n <namespace>
kubectl get cluster.postgresql.cnpg.io <name> -n <namespace> \
  -o jsonpath='{range .status.conditions[*]}{.type}={.status}{"\n"}{end}'
```

`ContinuousArchiving` and `LastBackupSucceeded` should both be `True`. While archiving fails, PostgreSQL keeps the change log on its own volume, which can fill up and stop the database.

### Take a backup by hand

Run this on the data plane. `<name>` is the `Cluster` name from the command above.

```bash
kubectl create -f - <<EOF
apiVersion: postgresql.cnpg.io/v1
kind: Backup
metadata:
  generateName: manual-
  namespace: <namespace>
spec:
  cluster:
    name: <name>
  method: plugin
  pluginConfiguration:
    name: barman-cloud.cloudnative-pg.io
EOF
```

## Restore

A restore creates a new database next to the old one. It never changes the original.

1. Create a new Resource with the same `database` and `version` as the original.
2. In its binding, use the same `objectStore` and name the original under `restore`:

   ```yaml
   restore:
     resource: orders-db
     targetTime: "2026-12-27T10:30:00Z"   # leave out for the latest state
   ```

3. Promote the binding, check the data, and point your Workload's `ref` at the new Resource.

[`samples/restore.yaml`](samples/restore.yaml) has both objects. Set `restore.environment` to restore from another environment, such as production into staging. That needs the same bucket and credentials in both. A restore can only read databases of the same project and namespace.

`targetTime` must be after a full backup finished and before the last change that reached the bucket. Outside that range the restore fails. For a quiet database, a time such as "a minute ago" is often too late, so leave `targetTime` out to get the newest data.

The new database has a new password. `restore` is only read when the database is created, so changing it later does nothing.

## Upgrade PostgreSQL

Raise `version` on the Resource and promote each binding to the new release. The database is offline while the upgrade runs, and standbys are then copied again from the primary.

Backups from before the upgrade cannot restore the new version. The upgraded database therefore writes to a new folder, and has no full backup until the next scheduled one. [Take a backup by hand](#take-a-backup-by-hand) as soon as the upgrade is done.

Test the upgrade in a lower environment first.

## Troubleshooting

The binding only says that the resource is not ready yet. The reason is on the data plane:

```bash
kubectl get cluster.postgresql.cnpg.io <name> -n <namespace> \
  -o jsonpath='{.status.phase}: {.status.phaseReason}{"\n"}'
kubectl logs <name>-1 -n <namespace> --all-containers --tail=50
```

**"Cluster is unrecoverable and needs manual intervention"** on a new database means that `initSQL` or the restore failed. Fixing the setting is not enough, because both only run once. Correct it, delete the binding with `retainPolicy: Delete`, then create it again.

**"no such key: objectStore"** on the binding means that `backup` or `restore` is set without `objectStore`.

## Limits

- Keep Resource names under about 40 characters. OpenRiti builds longer names from the Resource and environment names, and it fails to apply them above 63 characters.
- Backups go to S3-compatible storage with an access key. Azure Blob Storage, Google Cloud Storage, cloud IAM roles, volume snapshots and S3 servers with a private certificate authority are not supported yet.
- Connection pooling and dashboards are not set up. CloudNativePG supports both.
- Old backup folders are not removed when a database is deleted or upgraded. Delete them from the bucket yourself.

## Uninstall

Remove the databases first. If CloudNativePG goes first, nothing is left to clean up after them.

**1. Delete every database.** On the control plane, for each binding and then its Resource. This deletes the data:

```bash
kubectl patch resourcereleasebinding orders-db-development --type=merge \
  -p '{"spec":{"retainPolicy":"Delete"}}'
kubectl delete resourcereleasebinding orders-db-development
kubectl delete resource orders-db
```

Then check on each data plane that none is left:

```bash
kubectl get clusters.postgresql.cnpg.io -A
```

**2. Remove the ResourceType** from the control plane:

```bash
kubectl delete -f resource-type.yaml
```

**3. Remove the rest from each data plane.** Stop after the first command if anything else on the cluster uses CloudNativePG:

```bash
kubectl delete -f cluster-agent-cloudnative-pg-rbac.yaml
helm uninstall plugin-barman-cloud -n cnpg-system
kubectl delete clusterimagecatalog postgresql-standard-trixie
helm uninstall cnpg -n cnpg-system
kubectl delete namespace cnpg-system
```

**4. Remove the CRDs.** Helm keeps them on purpose, because deleting a CRD deletes every object of that kind on the cluster. Only do this if the check in step 1 found nothing:

```bash
kubectl get crd -o name | grep 'cnpg\.io$' | xargs kubectl delete
```

Backups stay in the bucket.

## Compatibility

| Component | Version | Notes |
| :-------- | :------ | :---- |
| **OpenRiti** | `1.4.x` | Tested with 1.4.0-m.4. Earlier releases use a different API group |
| **CloudNativePG** | `1.31.x` | Tested with 1.31.0 (chart 0.30.0) |
| **Barman Cloud plugin** | `0.16.x` | Tested with 0.16.0 (chart 0.9.0) |
| **PostgreSQL** | 15 to 19 | |
