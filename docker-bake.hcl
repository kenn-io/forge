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

# Release image inputs for the external release pipeline.
variable "VERSION" {
  default = "dev"
}

variable "OCI_VERSION" {
  default = trimprefix(VERSION, "v")
  validation {
    condition     = OCI_VERSION != "" && OCI_VERSION == trimprefix(VERSION, "v")
    error_message = "OCI_VERSION must match VERSION without the leading v."
  }
}

variable "COMMIT" {
  default = "unknown"
  validation {
    condition     = (VERSION == "dev" && COMMIT == "unknown") || can(regex("^[0-9a-f]{40}$", COMMIT))
    error_message = "Release builds require COMMIT to be the full 40-character source SHA."
  }
}

variable "REVISION" {
  default = COMMIT
  validation {
    condition     = REVISION == COMMIT
    error_message = "REVISION must match COMMIT."
  }
}

variable "BUILD_DATE" {
  default = ""
  validation {
    condition     = (VERSION == "dev" && BUILD_DATE == "") || can(timeadd(BUILD_DATE, "0s"))
    error_message = "Release builds require BUILD_DATE to be an RFC3339 timestamp."
  }
}

variable "OCI_OUTPUT_DIR" {
  default = "./dist"
}

target "image" {
  # Forge's Dockerfile calls the binary's commit argument REVISION.
  args = {
    VERSION    = VERSION
    REVISION   = COMMIT
    BUILD_DATE = BUILD_DATE
  }
  # The release check needs these labels in Bake's plan, before Dockerfile LABELs apply.
  labels = {
    "org.opencontainers.image.created"  = BUILD_DATE
    "org.opencontainers.image.licenses" = "MIT"
    "org.opencontainers.image.revision" = COMMIT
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
