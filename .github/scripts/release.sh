#!/usr/bin/env bash
# The steps of .github/workflows/release.yml. "Release sequence" in
# DEVELOPER.md tells how to use them.
#
# Each step can run again: after the tag exists, check, wait-edge and
# merge do nothing.
set -euo pipefail

stable=home_assistant/wyze_bridge
edge=home_assistant/wyze_bridge_edge
workflow=docker-image.yml
polls=${POLLS:-120}
pause=${PAUSE:-20}

version=$(awk -F': ' '$1=="version"{print $2; exit}' $stable/config.yaml)
tag=v$version

fail() {
  echo "::error::$*"
  exit 1
}

# released prints the commit of the tag, or nothing.
released() {
  git ls-remote origin "refs/tags/$tag" | cut -f1
}

# dev may only get the version stamp of the edge build after the release
# branch was made.
dev_moved() {
  local base
  base=$(git merge-base origin/dev HEAD)
  git diff --name-only "$base" origin/dev | grep -vxF "$edge/config.yaml" || true
}

check() {
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "$stable/config.yaml has version '$version'"
  [[ ${GITHUB_REF_NAME:-release/$version} == "release/$version" ]] ||
    fail "branch $GITHUB_REF_NAME has version $version in $stable/config.yaml"
  if [[ -n $(released) ]]; then
    echo "$tag exists"
    return
  fi

  local newest
  newest=$(git ls-remote --tags --refs origin 'v*' | sed -n 's#.*refs/tags/v\([0-9]*\.[0-9]*\.[0-9]*\)$#\1#p' | sort -V | tail -1)
  [[ -z $newest || $(printf '%s\n%s\n' "$version" "$newest" | sort -V | tail -1) == "$version" ]] ||
    fail "$version is below the newest release $newest"
  [[ $(sed -n 's/^## //p' $stable/CHANGELOG.md | head -1) == "$version" ]] ||
    fail "the first section of $stable/CHANGELOG.md is not $version"

  local base files
  base=$(git merge-base origin/dev HEAD)
  files=$(git diff --name-only "$base" HEAD)
  [[ -n $files ]] || fail "the release commit is already on dev"
  files=$(grep -vE "^($stable/|BACKLOG_ANALYSIS\.md$)" <<<"$files" || true)
  [[ -z $files ]] || fail "push these files to dev first: ${files//$'\n'/ }"
  files=$(dev_moved)
  [[ -z $files ]] || fail "dev has changes that the release branch does not have: ${files//$'\n'/ }"

  files=$(diff -rq $stable $edge | grep -vE "/(CHANGELOG\.md|Dockerfile|config\.yaml) differ$" || true)
  [[ -z $files ]] || fail "the add-on folders differ: $files"
  diff <(sed '1,/^stage:/d' $stable/config.yaml) <(sed '1,/^stage:/d' $edge/config.yaml) ||
    fail "options or schema of the two config.yaml files differ"
  diff $stable/Dockerfile <(sed 's/docker-wyze-bridge:edge$/docker-wyze-bridge:latest/' $edge/Dockerfile) ||
    fail "the two add-on Dockerfiles differ in more than the image tag"

  # Edge builds use the head of the fork's edge branch, and release builds
  # use the pin. A different pin releases code that edge did not have.
  local fork pin head
  fork=$(sed -n 's/^ARG GO2RTC_REPO=//p' docker/Dockerfile | head -1)
  pin=$(sed -n 's/^ARG GO2RTC_REF=//p' docker/Dockerfile | head -1)
  head=$(git ls-remote "$fork" refs/heads/edge | cut -f1)
  [[ $pin == "$head" ]] || fail "docker/Dockerfile pins go2rtc at $pin, and the fork's edge branch is at $head"

  [[ $(gh release view "$tag" --json isDraft,body --jq '.isDraft and (.body | length > 0)') == true ]] ||
    fail "there is no draft release $tag with notes"
  echo "$tag is ready"
}

# wait-edge waits until dev is built and main has dev's edge folder. The
# merge is then clean.
wait_edge() {
  [[ -z $(released) ]] || return 0
  local i sha status conclusion
  for ((i = 0; i < polls; i++)); do
    git fetch -q origin dev main
    read -r sha status conclusion < <(gh run list --workflow $workflow --branch dev --event push --limit 1 \
      --json headSha,status,conclusion --jq '.[0] | "\(.headSha) \(.status) \(.conclusion)"') || true
    if [[ $status == completed ]] && git diff --quiet "$sha" origin/dev -- . \
      ":(exclude)$stable" ":(exclude)$edge/config.yaml" ":(exclude)BACKLOG_ANALYSIS.md"; then
      [[ $conclusion == success ]] || fail "the edge build of $sha ended with $conclusion"
      if git diff --quiet origin/main origin/dev -- $edge; then
        echo "dev is built at $sha"
        return
      fi
    fi
    echo "waiting for the edge build of dev"
    sleep "$pause"
  done
  fail "no finished edge build of dev"
}

# merge moves dev to the release commit, merges it into main and tags the
# merge commit, all in one push.
merge() {
  [[ -z $(released) ]] || return 0
  local files dev
  git config user.name "$(git log -1 --format=%an)"
  git config user.email "$(git log -1 --format=%ae)"
  git fetch -q origin dev main
  files=$(dev_moved)
  [[ -z $files ]] || fail "dev has changes that the release branch does not have: ${files//$'\n'/ }"
  git rebase -q origin/dev
  dev=$(git rev-parse HEAD)
  git checkout -q --detach origin/main
  git merge -q --no-ff -m "Release $version" "$dev"
  git diff --quiet "$dev" HEAD || fail "main has changes that dev does not have"
  git tag "$tag"
  git push --atomic origin "$dev:refs/heads/dev" HEAD:refs/heads/main "refs/tags/$tag"
}

# wait-images waits for the builds of main and of the tag.
wait_images() {
  local i sha runs image
  sha=$(released)
  for ((i = 0; i < polls; i++)); do
    runs=$(gh run list --workflow $workflow --commit "$sha" --event push \
      --json headBranch,status,conclusion --jq '.[] | "\(.headBranch) \(.status) \(.conclusion)"')
    if grep -E ' completed ' <<<"$runs" | grep -v ' success$'; then
      fail "a build of $tag failed; run its failed jobs again, then this job"
    fi
    if grep -qx "main completed success" <<<"$runs" && grep -qx "$tag completed success" <<<"$runs"; then
      image=ghcr.io/${GITHUB_REPOSITORY,,}
      docker manifest inspect "$image:$version" >/dev/null
      docker manifest inspect "$image-homeassistant:$version" >/dev/null
      echo "the images of $version exist"
      return
    fi
    echo "waiting for the builds of main and $tag"
    sleep "$pause"
  done
  fail "the builds of main and $tag did not finish"
}

publish() {
  gh release edit "$tag" --draft=false --latest --verify-tag
}

# tag-fork tags the pinned commit of the go2rtc fork. FORK_SSH_KEY is a
# deploy key of the fork with write access.
tag_fork() {
  local pin remote work key
  pin=$(sed -n 's/^ARG GO2RTC_REF=//p' docker/Dockerfile | head -1)
  if [[ -z ${FORK_SSH_KEY:-} ]]; then
    echo "::notice::No GO2RTC_DEPLOY_KEY secret. Tag the go2rtc fork by hand: git push origin $pin:refs/tags/$tag"
    return
  fi
  remote=${FORK_REMOTE:-git@github.com:IDisposable/go2rtc.git}
  key=$(mktemp)
  printf '%s\n' "$FORK_SSH_KEY" >"$key"
  export GIT_SSH_COMMAND="ssh -i $key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new"
  if [[ -z $(git ls-remote "$remote" "refs/tags/$tag") ]]; then
    work=$(mktemp -d)
    git init -q "$work"
    git -C "$work" fetch -q --depth 1 "$remote" "$pin"
    git -C "$work" push "$remote" "$pin:refs/tags/$tag"
  fi
  rm -f "$key"
}

# cleanup removes the release branch.
cleanup() {
  git push origin --delete "release/$version" || true
}

case ${1:-} in
  check | merge | publish | cleanup) "$1" ;;
  wait-edge) wait_edge ;;
  wait-images) wait_images ;;
  tag-fork) tag_fork ;;
  *) fail "usage: $0 check|wait-edge|merge|wait-images|publish|tag-fork|cleanup" ;;
esac
