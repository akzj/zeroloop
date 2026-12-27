export function chatAction(text: string, attachmentCount: number) {
  const [name, ...args] = text.trim().split(/\s+/)
  const action = (['compact', 'stop', 'resume', 'status'] as const).find(command => name === '/' + command)
  if (!action) return 'message'
  return args.length || attachmentCount ? 'invalid' : action
}
