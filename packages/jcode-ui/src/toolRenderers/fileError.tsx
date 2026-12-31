import { isFileChangeTool, type ToolCall } from 'jcode-ui-core'

// An approval answers "may this run?". Once a mutation fails, the user
// needs its actual outcome in the same place, including on session replay.
export function fileFailureLabel(tool: ToolCall) {
  if (!isFileChangeTool(tool) || tool.status !== 'error') return null
  if (tool.errorCode === 'file_conflict') return 'Conflict'
  if (tool.errorCode === 'write_interrupted') return 'Check file'
  return 'Failed'
}

export function FileToolError({ message }: { message: string }) {
  return (
    <div
      className="max-h-72 overflow-y-auto whitespace-pre-wrap break-words px-3 py-2 font-mono text-xs"
      style={{ color: 'var(--jcode-color-destructive, var(--jcode-color-error-fg))', overflowWrap: 'anywhere' }}
    >
      {message}
    </div>
  )
}
