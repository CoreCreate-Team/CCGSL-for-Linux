// configLabels.ts — server.properties 的本地化词表与分组规则(配置概览卡)。
export const CONFIG_GROUP_ORDER = ['基础', '世界', '游戏规则', '性能', '网络', '其他'] as const
export type ConfigGroupName = (typeof CONFIG_GROUP_ORDER)[number]

export const CONFIG_LABELS: Record<string, [string, ConfigGroupName]> = {
  motd: ['服务器描述(MOTD)', '基础'],
  'server-name': ['服务器名称', '基础'],
  'server-ip': ['绑定 IP(留空监听全部)', '基础'],
  'server-port': ['服务器端口', '基础'],
  'server-portv6': ['服务器端口(IPv6)', '基础'],
  'max-players': ['最大玩家数', '基础'],
  'online-mode': ['正版验证', '基础'],
  'enable-status': ['在服务器列表显示状态', '基础'],
  'hide-online-players': ['隐藏在线玩家', '基础'],
  'log-ips': ['记录玩家 IP', '基础'],
  'player-idle-timeout': ['挂机踢出时间(分钟)', '基础'],
  'op-permission-level': ['OP 权限等级', '基础'],
  'function-permission-level': ['函数权限等级', '基础'],
  'default-player-permission-level': ['默认玩家权限', '基础'],
  'allow-cheats': ['允许作弊', '基础'],
  'enforce-secure-profile': ['强制聊天签名', '基础'],
  'snooper-enabled': ['允许统计数据上报', '基础'],
  'level-name': ['世界存档名称', '世界'],
  'level-seed': ['世界种子', '世界'],
  'level-type': ['世界类型', '世界'],
  'generate-structures': ['生成结构(村庄/要塞等)', '世界'],
  'allow-nether': ['允许下界', '世界'],
  'allow-end': ['允许末地', '世界'],
  'max-world-size': ['最大世界半径(格)', '世界'],
  'max-build-height': ['最大建筑高度', '世界'],
  'spawn-protection': ['出生点保护范围(格)', '世界'],
  'initial-enabled-packs': ['初始启用数据包', '世界'],
  'initial-disabled-packs': ['初始禁用数据包', '世界'],
  'content-log-file-enabled': ['内容日志写入文件', '世界'],
  gamemode: ['默认游戏模式', '游戏规则'],
  'force-gamemode': ['强制游戏模式', '游戏规则'],
  difficulty: ['游戏难度', '游戏规则'],
  hardcore: ['极限模式(死亡封禁)', '游戏规则'],
  pvp: ['允许玩家互斗(PVP)', '游戏规则'],
  'allow-flight': ['允许飞行', '游戏规则'],
  'spawn-monsters': ['生成怪物', '游戏规则'],
  'spawn-animals': ['生成动物', '游戏规则'],
  'spawn-npcs': ['生成村民', '游戏规则'],
  'enable-command-block': ['允许命令方块', '游戏规则'],
  'white-list': ['白名单', '游戏规则'],
  'enforce-whitelist': ['强制白名单', '游戏规则'],
  'allow-list': ['启用白名单(allowlist.json)', '游戏规则'],
  'texturepack-required': ['强制使用材质包', '游戏规则'],
  'server-authoritative-movement': ['服务端权威移动', '游戏规则'],
  'correct-player-movement': ['修正玩家移动', '游戏规则'],
  'server-authoritative-block-breaking': ['服务端权威破坏方块', '游戏规则'],
  'view-distance': ['视距(区块)', '性能'],
  'simulation-distance': ['模拟距离(区块)', '性能'],
  'max-tick-time': ['单 Tick 最大耗时(毫秒)', '性能'],
  'sync-chunk-writes': ['同步区块写入', '性能'],
  'max-chained-neighbor-updates': ['连锁方块更新上限', '性能'],
  'entity-broadcast-range-percentage': ['实体广播范围(%)', '性能'],
  'tick-distance': ['刻距(区块)', '性能'],
  'max-threads': ['最大工作线程数', '性能'],
  'use-native-transport': ['原生传输(Linux 优化)', '性能'],
  'enable-jmx-monitoring': ['启用 JMX 监控', '性能'],
  'enable-rcon': ['启用 RCON 远程控制', '网络'],
  'rcon.port': ['RCON 端口', '网络'],
  'rcon.password': ['RCON 密码', '网络'],
  'broadcast-rcon-to-ops': ['RCON 消息发给管理员', '网络'],
  'broadcast-console-to-ops': ['控制台消息发给管理员', '网络'],
  'enable-query': ['启用 Query 查询协议', '网络'],
  'query.port': ['Query 端口', '网络'],
  'network-compression-threshold': ['网络压缩阈值', '网络'],
  'compression-threshold': ['网络压缩阈值', '网络'],
  'compression-algorithm': ['网络压缩算法', '网络'],
  'rate-limit': ['连接频率限制', '网络'],
  'prevent-proxy-connections': ['拦截代理连接', '网络'],
  'resource-pack': ['资源包下载地址', '网络'],
  'resource-pack-prompt': ['资源包提示语', '网络'],
  'resource-pack-sha1': ['资源包 SHA1 校验', '网络'],
  'require-resource-pack': ['强制使用资源包', '网络'],
  'text-filtering-config': ['聊天文本过滤配置', '网络'],
  'bug-report-link': ['BUG 反馈链接', '网络'],
}

export const CONFIG_ENUMS: Record<string, Record<string, string>> = {
  difficulty: { peaceful: '和平', easy: '简单', normal: '普通', hard: '困难' },
  gamemode: { survival: '生存', creative: '创造', adventure: '冒险', spectator: '旁观' },
  'level-type': {
    'minecraft:normal': '默认(普通世界)', 'minecraft:flat': '超平坦',
    'minecraft:large_biomes': '巨型生物群系', 'minecraft:amplified': '放大化',
    'minecraft:single_biome_surface': '单一生物群系',
    normal: '默认(普通世界)', flat: '超平坦', largebiomes: '巨型生物群系',
    amplified: '放大化', default: '默认(普通世界)',
  },
  'op-permission-level': {
    '1': '1 - 可绕过出生点保护', '2': '2 - 可用大部分命令与命令方块',
    '3': '3 - 可用管理员命令(ban/op 等)', '4': '4 - 完全权限(含 /stop)',
  },
  'function-permission-level': {
    '1': '1 - 可绕过出生点保护', '2': '2 - 可用大部分命令与命令方块',
    '3': '3 - 可用管理员命令', '4': '4 - 完全权限',
  },
  'default-player-permission-level': {
    visitor: '访客(只能观看)', member: '成员(可正常游戏)', operator: '管理员(全部权限)',
  },
  'server-authoritative-movement': {
    'server-auth': '服务端权威', 'client-auth': '客户端权威',
    'server-auth-with-rewind': '服务端权威(带回滚)',
  },
  'compression-algorithm': { zlib: 'zlib(默认)', snappy: 'snappy', none: '不压缩' },
}

export type ConfigMeta = { comment: string; def: string; hasDefault: boolean; modified: boolean; kind: string }
export type ConfigRow = {
  key: string; label: string; title: string; kind: string; group: ConfigGroupName
  modified: boolean; enumValues?: string[]; enumLabels?: string[]
}

// 值比较用的归一化:去掉 server.properties 里的 `\:` 转义,大小写不敏感。
export function normEnumValue(v: unknown) {
  return String(v ?? '').trim().replace(/\\:/g, ':').toLowerCase()
}

export function enumValuesFor(key: string): string[] | undefined {
  const dict = CONFIG_ENUMS[key]
  return dict ? Object.keys(dict) : undefined
}

export function enumLabelsFor(key: string): string[] | undefined {
  const dict = CONFIG_ENUMS[key]
  if (!dict) return undefined
  return Object.entries(dict).map(([raw, zh]) => `${zh}（${raw.replace(/\\:/g, ':')}）`)
}

// 当前值在枚举表里的下标(-1 = 不认识,该行改用文本框,别丢值)。
export function enumIndex(row: ConfigRow, props: Record<string, string>) {
  if (!row.enumValues) return -1
  const cur = normEnumValue(props[row.key])
  return row.enumValues.findIndex((v) => normEnumValue(v) === cur)
}

export function isBoolProp(v: string) {
  return v === 'true' || v === 'false'
}

// 归一化「是否已修改」的比较值(与后端 parseServerProperties 一致:去空白 + 大小写不敏感)。
export function normPropValue(v: unknown) {
  return String(v ?? '').trim().toLowerCase()
}

export function buildConfigRow(
  key: string, configMeta: Record<string, ConfigMeta>, props: Record<string, string>,
): ConfigRow {
  const meta = configMeta[key]
  const entry = CONFIG_LABELS[key]
  const kind = meta?.kind || (isBoolProp(props[key] ?? '') ? 'bool' : '')
  const tips: string[] = []
  if (entry) tips.push(key)
  else tips.push(`${key}（未收录的配置项，按原键名显示）`)
  if (meta?.comment) tips.push(meta.comment)
  if (meta?.hasDefault) tips.push(`默认值: ${meta.def === '' ? '(空)' : meta.def}`)
  return {
    key,
    label: entry ? entry[0] : key,
    group: entry ? entry[1] : '其他',
    title: tips.join('\n'),
    kind: kind || 'text',
    modified: !!meta?.modified,
    enumValues: enumValuesFor(key),
    enumLabels: enumLabelsFor(key),
  }
}

// isRowModified 判断一行**当前**是否已修改:以当前输入值为准,规则与后端
// parseServerProperties 完全一致(只有收录了默认值的键才可能被标成"已修改")。
export function isRowModified(row: ConfigRow, configMeta: Record<string, ConfigMeta>, props: Record<string, string>): boolean {
  const meta = configMeta[row.key]
  if (!meta || !meta.hasDefault) return false
  return normPropValue(props[row.key]) !== normPropValue(meta.def)
}
