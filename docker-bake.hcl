variable "GITLAB_VERSION" {
  default = "19.1.1-ce.0"
}

variable "GITLAB_BASE_IMAGE" {
  default = "gitlab/gitlab-ce:${GITLAB_VERSION}"
}

variable "GITLAB_FIXTURE_RUNTIME_IMAGE" {
  default = "kenn-forge/gitlab-ce-fixture-runtime:${GITLAB_VERSION}"
}

variable "GITLAB_FIXTURE_IMAGE" {
  default = "kenn-forge/gitlab-ce-fixture:${GITLAB_VERSION}"
}

group "default" {
  targets = ["gitlab-fixture-runtime"]
}

target "gitlab-fixture-runtime" {
  context = "scripts/e2e/gitlab"
  dockerfile = "Dockerfile.fixture"
  args = {
    GITLAB_BASE_IMAGE = "${GITLAB_BASE_IMAGE}"
  }
  tags = ["${GITLAB_FIXTURE_RUNTIME_IMAGE}"]
}

target "gitlab-fixture" {
  context = "scripts/e2e/gitlab"
  dockerfile = "Dockerfile.prebaked"
  args = {
    GITLAB_RUNTIME_IMAGE = "${GITLAB_FIXTURE_RUNTIME_IMAGE}"
  }
  tags = ["${GITLAB_FIXTURE_IMAGE}"]
}

# Bake validates variables for every target, including unrelated GitLab
# fixtures. The release pipeline must validate its inputs before building.
variable "VERSION" {
  default = "dev"
}

variable "OCI_VERSION" {
  default = trimprefix(VERSION, "v")
}

variable "COMMIT" {
  default = "unknown"
}

variable "REVISION" {
  default = COMMIT
}

variable "BUILD_DATE" {
  default = ""
}

variable "OCI_OUTPUT_DIR" {
  default = "./dist"
}

target "image" {
  # COMMIT may be abbreviated. Use the full revision for both the binary and image.
  args = {
    VERSION    = VERSION
    REVISION   = REVISION
    BUILD_DATE = BUILD_DATE
  }
  # The release check needs these labels in Bake's plan, before Dockerfile LABELs apply.
  labels = {
    "org.opencontainers.image.created"  = BUILD_DATE
    "org.opencontainers.image.licenses" = "MIT"
    "org.opencontainers.image.revision" = REVISION
    "org.opencontainers.image.source"   = "https://github.com/kenn-io/forge"
    "org.opencontainers.image.version"  = OCI_VERSION
  }
}

target "oci" {
  name     = "oci-${arch}"
  inherits = ["image"]
  matrix = {
    arch = ["amd64", "arm64"]
  }
  platforms = ["linux/${arch}"]
  output = [{
    type = "oci"
    dest = "${OCI_OUTPUT_DIR}/${arch}.oci.tar"
  }]
}
