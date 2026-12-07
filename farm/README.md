# The ICT worker farm

Jenkins pipelines for the **ICT (Image Composer Tool) worker farm**: a pool of
identical jobs (`worker-01`, `worker-02`, …) for ad-hoc image builds. Paste a
template into a worker, tweak the parameters and build. The worker pulls its
ICT image, `BUILDER_IMAGE`, builds the image in an ephemeral container of it
and publishes the artefacts to Artifactory. Each farm's seed sets the
`BUILDER_IMAGE` its workers default to. The web UI's backend, `ict-server`,
dispatches every build to a worker, and the local stack (`docker-compose.yml`)
runs these same pipelines on one machine.

The pipelines load no shared library: everything they run is in `farm/`.

<!-- The diagrams are SVG files exported from Excalidraw with the scene embedded. To edit one,
     open it at https://excalidraw.com, change it, and export it as SVG again with "Embed scene" on. -->
![A farm: the seed job generates identical worker jobs; ict-server starts an idle worker with a template; each worker build runs CLEAN, BUILD in the ICT image, PUBLISH to Artifactory, and archives its manifest and log](../docs/user-guide/_assets/farm-overview.svg)

In words: the seed job loads its Jenkinsfile from `farm/`, generates the worker
jobs with Job DSL, and runs each one once with `PARAMS_ONLY`. `ict-server`
starts an idle worker with the template (`TEMPLATE_YAML`). Every worker build
loads its Jenkinsfile, configuration and scripts from `main`, then runs CLEAN,
BUILD (in the ICT image `BUILDER_IMAGE` names, pulled afresh), PUBLISH (to
Artifactory), and archives the upload manifest and the log.

- [Words used here](#words-used-here)
- [Layout](#layout)
- [Setting up in Jenkins](#setting-up-in-jenkins)
- [A worker build](#a-worker-build)
- [The ICT image](#the-ict-image)
- [Configuration](#configuration)
- [What the pipelines need](#what-the-pipelines-need)
- [Tests](#tests)

## Words used here

| Word | Meaning |
|---|---|
| Farm | One Jenkins folder holding a seed job and the worker jobs it generates. The local stack has `farm-local` |
| Seed job | The job that runs `pipelines/worker-seed/Jenkinsfile` and (re)generates the farm's workers. Any name works |
| Worker job | One of the generated jobs, `worker-01` … `worker-NN`. Each runs one build at a time with `pipelines/worker/Jenkinsfile` |
| `BUILDER_IMAGE` | The ICT container image a build runs in; see [The ICT image](#the-ict-image) |
| Job DSL | The Jenkins plugin the seed uses to create jobs from a script. A Jenkins administrator approves every new version of that script |
| `readTrusted` | The Jenkins step that reads a file from the same repository revision as the Jenkinsfile, without checking anything out |
| `PARAMS_ONLY` | A worker build that only refreshes the job's parameters and builds nothing |
| Artefact | A file a build produces, such as the image or its SBOM, published to Artifactory |

## Layout

Paths in this file are relative to `farm/`, unless they start with `farm/`.

```
farm/
  pipelines/
    worker-seed/Jenkinsfile  generates <BASE_FOLDER>/workers/worker-NN
    worker/Jenkinsfile       what every worker runs
  scripts/                   every shell step, one file each
    reclaim-workspace.sh     CLEAN:   empty the workspace, root-owned leftovers included
    run-ict-builder.sh       BUILD:   run the ICT image's container-build.sh
    artifactory-upload.sh    PUBLISH: curl -T each artefact to Artifactory
  config/
    farm.yaml                parameter defaults, workspace naming, seed and Artifactory settings
    ict-builder-image.txt    the seed's first BUILDER_IMAGE, and the fallback
  tests/run.sh               tests for scripts/
```

The Jenkinsfiles read `config/` and `scripts/` with `readTrusted`, so they
always come from the same revision as the Jenkinsfile, and nothing is checked
out on the agent. `readTrusted` paths start at the repository root, so each
Jenkinsfile names this directory once, as `farmDir`, and the seed also builds
the workers' Script Path from it. To move `farm/`, change `farmDir` in both
Jenkinsfiles and the Script Path of every seed job.

## Setting up in Jenkins

1. Create the two credentials `config/farm.yaml` names (see
   [What the pipelines need](#what-the-pipelines-need)), and a folder for the
   farm, e.g. `ict-farm`.
2. In it, create a Pipeline job `worker-seed`: *Pipeline script from SCM*, Git,
   `https://github.com/open-edge-platform/image-composer-tool.git`, branch
   `main`, Script Path `farm/pipelines/worker-seed/Jenkinsfile`,
   *Lightweight checkout* on.
3. Build it, with `BUILDER_IMAGE` set to the ICT image this farm builds with.
   It creates `ict-farm/workers/worker-01` … `worker-10` and queues a
   `PARAMS_ONLY` build of each, which also proves every worker can load its
   pipeline.
4. Point `ict-server` at the farm: `JENKINS_URL` (the controller's URL),
   `JENKINS_USER` and `JENKINS_TOKEN` (a user, and an API token of it, that may
   read and build the workers), and `JENKINS_WORKERS_PATH`, the workers'
   folder: `ict-farm/workers` here, which is also its default.

Re-run the seed after changing `WORKER_COUNT`, `BUILDER_IMAGE` or
`config/farm.yaml`.

Workers load their pipeline from `main` at the start of every build, so a
change to `farm/` reaches every farm when its pull request merges. The first
load on a controller fetches this repository into the controller's Git cache;
later loads fetch only new commits.

That is not when the backend changes: `ict-server` changes when its
deployment is updated. So a change to `farm/` has to keep working with the
`ict-server` each deployment runs at the time: the parameters it sends
(`TEMPLATE_YAML`, `OEP_INSTALLER_TOKEN`) and the console lines it reads the
artefact list from (those `scripts/artifactory-upload.sh` prints).

| Seed parameter | Default | |
|---|---|---|
| `BASE_FOLDER` | the seed's own folder | existing folder to create `workers/` in |
| `WORKER_COUNT` | `10` | 1–99; lowering it deletes the trimmed workers |
| `FARM_BRANCH` | `main` | branch of this repository the workers load `farm/pipelines/worker/Jenkinsfile` from; set it to try out a pull request's branch |
| `BUILDER_IMAGE` | the previous run's; at first `config/ict-builder-image.txt`'s | ICT image the farm builds with: the default of every worker's `BUILDER_IMAGE`. Empty means `config/ict-builder-image.txt`'s |
| `DRY_RUN` | `false` | print the Job DSL instead of applying it (the build ends `NOT_BUILT`) |
| `TRIGGER_PARAMS_BUILD` | `true` | queue a `PARAMS_ONLY` build of every worker afterwards |

`BUILDER_IMAGE` is the one seed parameter that defaults to what the previous
run used, so re-running the seed for another reason keeps the farm on its
image. A new value needs no new script approval: the seed hands it to the Job
DSL script as the variable `builderImage` rather than writing it into the
script.

The seed only generates `workers/` and the jobs in it, never `BASE_FOLDER`
itself. Job DSL deletes whatever a seed stops generating, so changing
`BASE_FOLDER` later deletes the old `workers/` folder, but nothing else that
lives next to it.

## A worker build

| Stage | |
|---|---|
| `CLEAN` (if `CLEANWS`) | `reclaim-workspace.sh` empties the workspace: as the agent user; then as root in a throwaway container if anything was root-owned; then with passwordless sudo. Fails if the workspace still is not empty. |
| `BUILD` | `TEMPLATE_YAML` goes to `params/template.yaml`, then `run-ict-builder.sh` pulls `BUILDER_IMAGE` and builds the template in it; see [The ICT image](#the-ict-image). Artefacts come back in `upload/<systemConfig name>/`. |
| `PUBLISH` | `artifactory-upload.sh` uploads everything under `upload/`, keeping relative paths, to `https://<artifactory.server>/artifactory/<artifactory.repo>/<job>/<yyyyMMdd-HHmm>/` (`config/farm.yaml`). |
| post | archives `upload/UPLOAD-MANIFEST.txt` and `upload/image-composer-tool.log`. |

`PARAMS_ONLY=true` skips all of it and only refreshes the job's parameters.

Worker parameters: `NODE_LABEL`, `CUSTOM_WORKSPACE`, `CLEANWS`, `PARAMS_ONLY`,
`TEMPLATE_YAML`, `ICT_BUILD_CMD`, `OEP_INSTALLER_TOKEN` and `BUILDER_IMAGE`.
`CUSTOM_WORKSPACE` defaults to `<workspace.root>/ICT_farm_<job>/` and
`BUILDER_IMAGE` to the seed's `BUILDER_IMAGE`; the rest come from
`config/farm.yaml`. `ICT_BUILD_CMD` must stay
`image-composer-tool build [FLAGS] image-templates/_ict_qa_active.yml`;
only its flags may change.

`BUILDER_IMAGE` is the ICT image the build pulls and runs. Set it on a build to
try another image there; re-run the seed with it to move the whole farm. Empty
means `config/ict-builder-image.txt`'s image, and so does a worker the seed has
not stamped yet. It is the one worker parameter `pipelines/worker/Jenkinsfile`
does not declare: Declarative rewrites the parameters a Jenkinsfile declares,
defaults included, on every build, but keeps one it did not declare, so the
default the seed stamped stays.

`OEP_INSTALLER_TOKEN` is a password parameter for a template whose
`systemConfig.oepInstaller` files live in a private GitHub repository: the
GitHub token the user entered for one build in the web UI. Jenkins masks it on
the build page; the worker writes it to a 0600 file, mounts that read-only into
the container as `ICT_OEP_INSTALLER_TOKEN_FILE`, never echoes it, and deletes
the file when the build ends. Leave it empty for every other template.

## The ICT image

Every build runs in an ICT image: `build/ict/Dockerfile` in this repository,
which compiles ICT into the image. The
image is the build's `BUILDER_IMAGE`, and it alone decides which ICT builds;
there is no choice of ICT repository, branch or commit. Every build first
pulls it, and fails if it cannot, so no build ever runs on a copy an agent
cached earlier, and a moving tag such as `ict:latest` is followed. BUILD logs
the digest of the image it pulled, and `UPLOAD-MANIFEST.txt` records it.

BUILD hands the template to the image's `/opt/ict/scripts/container-build.sh`
at `image-templates/_ict_qa_active.yml` in the image's ICT tree, so relative
paths in it (`additionalfiles/...`) resolve against the templates that ship
with that ICT. The build's work and cache directories are throwaway volumes,
and a build is capped at 90 minutes. An image that does not ship
`container-build.sh` is refused before anything runs.

BUILD also adds some of the agent's CAs to the image's trust store: those
whose subject matches `ICT_CA_SUBJECTS` (default `[Pp]roxy`). A
TLS-intercepting egress proxy re-signs all HTTPS under its own root, which a
stock image does not trust; that root is often published nowhere, but the
agent trusts it, so BUILD copies it from the agent each time.

With `HTTP_PROXY` and `HTTPS_PROXY` set on the agent, BUILD passes both, in
both spellings, to the container, with `NO_PROXY` set to `ICT_NO_PROXY`
(default: loopback only). Without them the container connects directly.

On a farm that builds with `ict:latest`, roll out a new ICT by pushing it as
`ict:latest`: the next build on every worker pulls it. Roll back by pushing
the previous image as `ict:latest` again. To move one farm to another image,
such as a dated `ict:<yyyymmdd>-<commit>` tag, re-run its seed with that
`BUILDER_IMAGE`; to try an image on one build, set `BUILDER_IMAGE` on that
build.

## Configuration

- **`config/farm.yaml`**: worker parameter defaults, workspace naming, seed
  settings (worker count, repository, branch) and the Artifactory target.
  A worker shows changed defaults once it has built again (a `PARAMS_ONLY`
  build is enough); re-running the seed does that for every worker.
- **`config/ict-builder-image.txt`**: the image a new seed offers as its
  `BUILDER_IMAGE`, and the one a build falls back to when `BUILDER_IMAGE` is
  empty. It names `localhost:5000/ict:dev`, the image the local stack builds,
  and the local stack replaces it with its `ICT_BUILDER_IMAGE`. This repository
  publishes no ICT image, so on a farm, build `build/ict/Dockerfile` (target
  `ict`), push it where the agents can pull it, and give it to the seed's first
  run as `BUILDER_IMAGE`. A seed that has run once keeps its own value, so
  editing this file does not move an existing farm. The contract with the
  image is spelled out at the top of `scripts/run-ict-builder.sh`.

## What the pipelines need

- **Plugins:** Pipeline (with Declarative, and Multibranch for `readTrusted`),
  Git, Job DSL, Pipeline Utility Steps (`readYaml`), Timestamper, Credentials
  Binding, Folders.
- **Credentials:** the two `config/farm.yaml` names: `seed.credentialsId`
  (reads this repository) and `artifactory.credentialsId` (deploys to
  Artifactory).
- **Agents labelled as `worker.nodeLabel` says** (`ict-build`), with docker.
  Behind a proxy, set `HTTP_PROXY` and `HTTPS_PROXY` on them.
- **Every `BUILDER_IMAGE` pullable without credentials**: BUILD does no
  `docker login`.

## Tests

From the repository root:

```sh
farm/tests/run.sh               # scripts/, against stub docker/curl/sudo
shellcheck farm/scripts/*.sh farm/tests/run.sh
```

The root-owned-leftover tests need docker and the `ubuntu:24.04` image
(override with `TEST_IMAGE=…`); they are skipped otherwise.

CI runs both on every pull request that changes `farm/`
(`.github/workflows/farm-tests.yml`). To run a changed pipeline end to end
before it reaches a farm, use the local stack ([Web UI Quick Start](../docs/user-guide/get-started/web-ui-quick-start.md)):
it runs `farm/` as it is on disk.
