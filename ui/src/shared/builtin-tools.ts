// The built-in tools the agent role registers (internal/role/agent/specs.go). The names are the
// values `agent.disabled_tools` and `agent.authz[*].tools` use. test/unit/mcp-lib.test.ts checks
// that this list equals the enum of `agent.disabled_tools` items in the config schema.

export interface BuiltinTool {
  name: string;
  zh: string;
  en: string;
}

export const BUILTIN_TOOLS: readonly BuiltinTool[] = [
  { name: "computer_info", zh: "查询桌面与系统权限", en: "Inspect desktop and system permissions" },
  { name: "computer_list_apps", zh: "列出应用（只读）", en: "List applications (read-only)" },
  { name: "computer_list_windows", zh: "列出窗口（只读）", en: "List windows (read-only)" },
  { name: "computer_open", zh: "打开桌面会话", en: "Open a desktop session" },
  { name: "computer_observe", zh: "获取桌面截图", en: "Observe the desktop" },
  { name: "computer_act", zh: "执行桌面输入动作", en: "Execute desktop input actions" },
  { name: "computer_snapshot", zh: "读取应用元素树", en: "Read an application element tree" },
  { name: "computer_ref_read", zh: "读取元素属性（只读）", en: "Read an element property (read-only)" },
  { name: "computer_ref_act", zh: "按元素 ref 操作", en: "Act on an element by ref" },
  { name: "computer_action_status", zh: "查询桌面动作状态", en: "Query desktop action status" },
  { name: "computer_renew", zh: "续期桌面会话", en: "Renew a desktop session" },
  { name: "computer_close", zh: "关闭桌面会话", en: "Close a desktop session" },
  { name: "computer_sessions", zh: "列出所属桌面会话", en: "List owned desktop sessions" },
  { name: "backend_acquire", zh: "获取后端排他租约", en: "Acquire an exclusive backend lease" },
  { name: "backend_renew", zh: "续期后端租约", en: "Renew a backend lease" },
  { name: "backend_release", zh: "释放后端租约", en: "Release a backend lease" },
  { name: "sys_info", zh: "查询设备信息与配额", en: "Query device info and quotas" },
  { name: "fs_download", zh: "下载文件", en: "Download a file" },
  { name: "fs_upload", zh: "上传文件", en: "Upload a file" },
  { name: "fs_read", zh: "读取文件", en: "Read a file" },
  { name: "fs_write", zh: "原子覆盖文件", en: "Atomically overwrite a file" },
  { name: "fs_edit", zh: "精确替换文件文本", en: "Replace exact text in a file" },
  { name: "fs_glob", zh: "按路径模式搜索", en: "Find paths by pattern" },
  { name: "fs_grep", zh: "按 RE2 搜索文本", en: "Search text with RE2" },
  { name: "fs_list", zh: "列出目录", en: "List a directory" },
  { name: "fs_stat", zh: "查询路径元数据", en: "Query path metadata" },
  { name: "fs_sha256", zh: "计算文件哈希", en: "Compute a file's SHA-256" },
  { name: "fs_mkdir", zh: "创建目录", en: "Create a directory" },
  { name: "fs_move", zh: "移动文件或目录", en: "Move a file or directory" },
  { name: "fs_delete", zh: "删除路径", en: "Delete a path" },
  { name: "exec_run", zh: "直接按 argv 执行命令", en: "Run a command directly from argv" },
  { name: "exec_output", zh: "分页读取执行输出", en: "Read command output in pages" },
  { name: "pty_open", zh: "打开交互终端", en: "Open an interactive terminal" },
  { name: "pty_write", zh: "写入所属终端", en: "Write to an owned terminal" },
  { name: "pty_read", zh: "读取终端增量输出", en: "Read incremental terminal output" },
  { name: "pty_resize", zh: "调整终端尺寸", en: "Resize a terminal" },
  { name: "pty_signal", zh: "向终端发送信号", en: "Send a signal to a terminal" },
  { name: "pty_transfer", zh: "交接终端所有权", en: "Hand over terminal ownership" },
  { name: "pty_close", zh: "关闭所属终端", en: "Close an owned terminal" },
  { name: "pty_list", zh: "列出可见终端", en: "List visible terminals" },
  { name: "delegate_list", zh: "列出委托运行器、任务与活会话", en: "List delegate runners, tasks and live sessions" },
  { name: "delegate_run", zh: "在设备上启动本地 Agent 任务", en: "Start a local agent task on the device" },
  { name: "delegate_output", zh: "分页读取委托任务输出", en: "Read delegate task output in pages" },
  { name: "delegate_send", zh: "向活会话注入一条消息", en: "Inject a message into a live session" },
  { name: "delegate_cancel", zh: "取消委托任务", en: "Cancel a delegate task" },
];

export const BUILTIN_TOOL_NAMES: readonly string[] = BUILTIN_TOOLS.map((t) => t.name);

export function isBuiltinTool(name: string): boolean {
  return BUILTIN_TOOL_NAMES.includes(name);
}
