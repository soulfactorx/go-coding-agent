# go-coding-agent

`gca`는 순수 Go로 만든 미니멀 터미널 코딩 에이전트입니다. Mario Zechner의 [pi](https://pi.dev)가 보여준 철학을 Go로 다시 구현했습니다. pi와는 관계없는 독립 프로젝트입니다.

- **표준 라이브러리만 사용합니다.** 외부 Go 모듈, cgo, Node가 필요 없고 바이너리 하나로 끝납니다.
- **도구는 네 개입니다.** `read`, `bash`, `edit`, `write`. 나머지는 모델이 bash로 해결합니다.
- **숨기는 것이 없습니다.** 시스템 프롬프트는 짧고, `gca --show-system-prompt`로 전문을 볼 수 있습니다.

## 시작하기

Go 1.24 이상이 필요합니다.

```sh
go install github.com/soulfactorx/go-coding-agent/cmd/gca@latest
export ANTHROPIC_API_KEY=...
cd my-project && gca
```

```sh
gca "테스트가 왜 실패하는지 찾아줘"          # 첫 메시지와 함께 시작
gca -c                                       # 이 디렉터리의 마지막 세션 이어가기
gca -p "이 저장소를 요약해줘"                # 답만 출력하고 종료
git diff | gca -p "이 변경을 리뷰해줘"       # 표준 입력도 읽음
gca --json "..."                             # 모든 이벤트를 JSONL로 출력
gca @design.png @spec.md "이대로 구현해줘"   # 파일과 이미지 첨부
gca --tools read,grep,find,ls                # 읽기 전용
```

> **주의: 권한 확인이 없습니다.** 에이전트는 묻지 않고 명령을 실행하고 파일을 고칩니다. 여러분의 계정이 할 수 있는 일은 모두 할 수 있습니다. 신뢰할 수 없는 코드나 무인 작업에는 컨테이너나 VM 안에서 실행하세요.

## 철학

pi에서 가져온 원칙은 "필요하지 않으면 만들지 않는다"입니다. 아래는 일부러 뺀 기능과 대신 쓰는 방법입니다.

| 없는 것 | 대신 |
|---|---|
| MCP | README가 있는 CLI 도구를 bash로 실행합니다. 설명은 필요할 때만 읽으므로 컨텍스트를 차지하지 않습니다. |
| 서브 에이전트 | bash에서 `gca -p "..."`를 실행하거나, 별도 세션에서 조사한 결과를 파일로 남깁니다. |
| 플랜 모드 | `PLAN.md`에 계획을 씁니다. 쓰기를 막으려면 `--tools read,grep,find,ls`를 씁니다. |
| 할 일 목록 | `TODO.md`에 씁니다. |
| 백그라운드 bash | tmux를 씁니다. 무엇이 돌고 있는지 직접 볼 수 있습니다. |
| 권한 팝업 | 컨테이너로 격리합니다. |
| 최대 단계 수 | 모델이 끝낼 때까지 돌고, `Esc`로 멈춥니다. |

## 대화형 사용

출력은 터미널의 일반 스크롤백에 쌓이므로 스크롤, 검색, 복사가 평소처럼 됩니다.

| 키 | 동작 |
|---|---|
| `Enter` | 전송. 작업 중이면 현재 단계가 끝난 직후 전달(방향 수정) |
| `Alt+Enter` | 작업 중이면 모든 일이 끝난 뒤 전달(후속 작업) |
| `Esc` | 중단. 전달되지 않은 메시지는 입력창으로 돌아옴 |
| `Ctrl+J` 또는 `\` 다음 `Enter` | 줄바꿈 |
| `Tab` | `/명령`과 `@파일` 완성 |
| `Shift+Tab`, `Ctrl+L` | thinking 수준, 모델 선택 |
| `Ctrl+O`, `Ctrl+T` | 도구 출력 전체 보기, thinking 표시 |
| `Ctrl+C` | 입력 지우기, 두 번 누르면 종료 |

명령은 `/model`, `/thinking`, `/new`, `/resume`, `/tree`, `/compact`, `/name`, `/session`, `/help`, `/quit`입니다. `!명령`은 직접 실행한 결과를 모델에 공유하고, `!!명령`은 공유하지 않습니다.

## 세션

세션은 `~/.gca/sessions/` 아래에 추가 전용 JSONL로 저장됩니다. 항목마다 부모 ID가 있어 파일 하나가 트리가 됩니다. `/tree`로 이전 지점에 돌아가 다시 시작해도 기존 가지는 그대로 남습니다. 형식은 [`session/session.go`](session/session.go)에 있습니다.

컨텍스트가 한도에 가까워지면 대화를 요약으로 바꿉니다. 원본은 파일에 남습니다.

## 맞춤 설정

모두 `~/.gca/`(또는 `$GCA_HOME`)에 둡니다.

| 위치 | 내용 |
|---|---|
| `AGENTS.md` | 모든 프로젝트에 적용할 지침. 상위 디렉터리부터 현재 디렉터리까지의 `AGENTS.md`나 `CLAUDE.md`도 읽음 |
| `SYSTEM.md`, `APPEND_SYSTEM.md` | 기본 시스템 프롬프트 교체, 추가 |
| `prompts/이름.md` | `/이름`으로 쓰는 템플릿. `$1`~`$9`, `$@` 치환. 프로젝트의 `.gca/prompts/`도 읽음 |
| `skills/이름/SKILL.md` | 이름과 설명만 프롬프트에 들어가고 본문은 필요할 때 읽음. `~/.agents/skills/`, 프로젝트의 `.agents/skills/`와 `.gca/skills/`도 읽음 |
| `tools/` | 실행 파일로 만든 도구 |
| `settings.json` | 모델과 프로바이더 |

프로젝트 디렉터리에서는 텍스트(지침, 템플릿, 스킬)만 읽습니다. 설정과 실행 파일은 읽지 않으므로, 저장소를 복제한 것만으로 API 주소가 바뀌거나 코드가 실행되지는 않습니다.

### 도구 추가

어떤 언어로 만든 실행 파일이든 도구가 됩니다. `--describe`에 JSON으로 답하고, 평소에는 표준 입력으로 인자를 받아 결과를 출력하면 됩니다. 0이 아닌 종료 코드는 오류로 전달됩니다.

```sh
#!/bin/sh
# ~/.gca/tools/weather   (chmod +x)
if [ "$1" = --describe ]; then
  echo '{"name":"weather","description":"Current weather for a city",
         "input_schema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}'
  exit
fi
curl -s "https://wttr.in/$(jq -r '.city|@uri')?format=3"
```

한 번만 쓸 때는 `gca --tool ./weather`로 불러옵니다.

### 모델

기본 모델은 `claude-opus-5-6`입니다. 이 모델은 조직에 30일 데이터 보존이 필요하므로, 보존하지 않는 조직은 `claude-opus-5-5` 등을 고르세요. 내장 프로바이더는 `anthropic`, `openai`, `openrouter`, `ollama`이고, 뒤의 셋은 Chat Completions API를 씁니다.

```sh
gca --model claude-sonnet-5-6 --thinking high
OPENROUTER_API_KEY=... gca --model openrouter/<모델 ID>
gca --model ollama/<모델 이름>
```

```json
{
  "model": "claude-opus-5-6",
  "thinking": "medium",
  "providers": {
    "local": {
      "api": "openai",
      "baseUrl": "http://localhost:8000/v1",
      "apiKeyEnv": "LOCAL_API_KEY",
      "models": [{ "id": "my-model", "contextWindow": 65536 }]
    }
  }
}
```

Anthropic API를 직접 쓸 때는 안전 분류기가 거절한 요청을 다른 모델이 이어받는 서버 측 fallback이 켜져 있고, 그런 일이 생기면 화면에 알립니다.

## 구조

| 패키지 | 역할 |
|---|---|
| `llm` | 공통 메시지 모델, Anthropic Messages와 OpenAI 호환 스트리밍 클라이언트 |
| `agent` | 에이전트 루프, 메시지 큐, 재시도, 압축 |
| `tools` | 내장 도구와 외부 도구 |
| `session` | JSONL 세션 트리 |
| `internal/term` | raw 모드, 키 해석, 편집기, 화면 갱신, 한글 폭 계산 |
| `internal/config`, `internal/app` | 설정과 프롬프트, 대화형 및 출력 모드 |

앞의 네 패키지는 다른 Go 프로그램에서 가져다 쓸 수 있습니다.

```sh
go test ./...
CGO_ENABLED=0 go build ./cmd/gca
```

대화형 모드는 Linux, macOS, FreeBSD를 지원합니다. Windows에서는 `-p` 모드만 되므로 대화형은 WSL에서 쓰세요.
