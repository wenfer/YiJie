import json

# 子风险条目：(编号, 名称, 基线分值w, ΔB1, ΔB2a(B2-1~9), ΔB2b(B2-10~11), ΔB3, 对应概算线项)
# 每行消除分值之和 <= w，最终残余 f = w - (ΔB1+ΔB2a+ΔB2b+ΔB3)
dims = [
    ("D1 数据资产不可逆损失（权重35）", 35.0, [
        ("D1a", "Intake覆盖写/DeleteItem先删盘后提交/转存非幂等", 14.0, 12.6, 0.0, 0.0, 0.0, "B1-3,B1-7"),
        ("D1b", "统一备份恢复互覆(O-2)、备份膨胀磁盘满/pre-swap裸拷/30s超时/256MB上限", 12.0, 7.0, 0.0, 0.0, 3.8, "B1-7(部分),B3-4(及本线补充项)"),
        ("D1c", "Work/源投影错乱、native误标健康与.strm局部遍历误清/断点写坏", 9.0, 0.0, 6.6, 0.6, 0.6, "B2-1/2/3/5; B2-10,B3-2"),
    ]),
    ("D2 安全与供应链红线（权重25）", 25.0, [
        ("S1", "沙箱allow_degraded自我授权与插件市场无签名/镜像前缀投毒", 13.0, 10.2, 0.0, 0.0, 0.2, "B1-1,B1-2"),
        ("S2", "HTTP代理.lan内网SSRF、302/LiveTV跨域凭据头泄露", 6.0, 4.4, 0.0, 0.0, 0.2, "B1-9"),
        ("S3", "播放进度/收藏越权篡改与IM回调重放", 6.0, 4.4, 0.0, 0.0, 0.2, "B1-8,B1-10"),
    ]),
    ("D3 核心功能正确性与服务可用性（权重25）", 25.0, [
        ("F1", "Episode串集/层级写错、MountSource顶替与user_work_state双轨竞态", 12.0, 0.0, 9.6, 0.0, 0.0, "B2-1~B2-5"),
        ("F2", "事件风暴/队列静默丢弃、外部RPC无超时锁死与内存OOM", 9.0, 0.0, 6.8, 0.0, 0.4, "B2-6,B2-8,B2-9; B3-2(部分)"),
        ("F3", "Jellyfin基线漂移与云端禁直放400/适配映射错配", 4.0, 1.0, 0.0, 0.8, 0.8, "B1-5; B2-11,B3-5"),
    ]),
    ("D4 外部账号与凭据安全（权重10）", 10.0, [
        ("A1", "RateBudget绕过/自我清退避/轮询塌缩与同步退避误判", 5.5, 0.0, 3.6, 0.9, 0.0, "B2-7; B2-10"),
        ("A2", "插件日志与last_error凭据明文泄露", 4.5, 3.3, 0.0, 0.0, 0.3, "B1-4"),
    ]),
    ("D5 运维成本与体验（权重5）", 5.0, [
        ("O1", "10s WalkDir机械盘不休眠、checkpoint与备份列表IO放大", 2.5, 0.0, 0.0, 0.0, 1.9, "B3-1,B3-2,B3-4"),
        ("O2", "ForceProxy带宽/CPU浪费、trace 5条诊断盲区与文档漂移", 2.5, 0.0, 0.0, 0.0, 1.8, "B3-3,B3-5,B3-6"),
    ]),
]

# 验证行与列闭合
w_tot=0.0
res_stage_totals={"B1_only":0.0,"A":0.0,"B1_B2full":0.0,"B":0.0}
deltas_sum={"B1":0.0,"B2a":0.0,"B2b":0.0,"B3":0.0}
dim_rows=[]
for dname,dw,items in dims:
    assert round(sum(it[2] for it in items),6)==dw, (dname,"weight sum")
    w_tot+=dw
    r_stage={"B1_only":0.0,"A":0.0,"B1_B2full":0.0,"B":0.0}
    for it in items:
        code,name,w,d1,d2a,d2b,d3,ref=it
        assert all(x>=0 for x in (d1,d2a,d2b,d3))
        f=round(w-(d1+d2a+d2b+d3),4)
        assert f>=0, (code,"negative final residual")
        # monotonicity automatic since deltas >=0
        r_b1=round(w-d1,4)
        r_a=round(w-d1-d2a,4)
        r_b12=round(w-d1-d2a-d2b,4)
        r_b=f
        assert r_b1>=r_a>=r_b12>=r_b, (code,"non-monotonic")
        for k,v in [("B1_only",r_b1),("A",r_a),("B1_B2full",r_b12),("B",r_b)]:
            r_stage[k]=round(r_stage[k]+v,4)
            res_stage_totals[k]=round(res_stage_totals[k]+v,4)
        for k,v in [("B1",d1),("B2a",d2a),("B2b",d2b),("B3",d3)]:
            deltas_sum[k]=round(deltas_sum[k]+v,4)
    dim_rows.append((dname,dw,r_stage))
assert w_tot==100.0
# 闭核对：消除分值之和 + 最终残余 = 100
assert round(sum(deltas_sum.values())+res_stage_totals["B"],6)==100.0
# 批次1+批次2+批次3消除 = 全量消除；B2a+B2b = 批次2消除
assert round(deltas_sum["B1"]+deltas_sum["B2a"]+deltas_sum["B2b"]+deltas_sum["B3"],6)==round(100-res_stage_totals["B"],6)

# Q包：消除代码整改后剩余敞口中30%的“回归逃逸敞口”（即各维剩余敞口×0.30）
def dim_res_Q(r): return round(r*0.70,4)

print("=== 子项残余明细表 ===")
for dname,dw,items in dims:
    print(dname)
    for it in items:
        code,name,w,d1,d2a,d2b,d3,ref=it
        print(f"  {code} w={w:.1f} ΔB1={d1:.1f} ΔB2a={d2a:.1f} ΔB2b={d2b:.1f} ΔB3={d3:.1f} f={w-(d1+d2a+d2b+d3):.1f} | 残余 B1后={w-d1:.1f}, A后={w-d1-d2a:.2f}, B1+B2后={w-d1-d2a-d2b:.2f}, B后={w-(d1+d2a+d2b+d3):.1f}")

print("\n=== 五维剩余敞口汇总 ===")
for dname,dw,rs in dim_rows:
    print(f"{dname}: w={dw:.0f}, B1后={rs['B1_only']:.2f}, A后={rs['A']:.2f}, B1+B2后={rs['B1_B2full']:.2f}, B后={rs['B']:.2f}, A+Q后={dim_res_Q(rs['A']):.4f}, B+Q后={dim_res_Q(rs['B']):.4f}")

print("\n=== 阶段总敞口与消除比例 ===")
stages_all={
    "现状(C)": (100.0,(0,0)),
    "仅批次1完成": (res_stage_totals["B1_only"], (67,116)),
    "方案A(准入门19项)": (res_stage_totals["A"], (150,242)),
    "批次1+2全量完成(21项)": (res_stage_totals["B1_B2full"], (162,261)),
    "方案B(全量27项)": (res_stage_totals["B"], (197,318)),
    "方案A+Q": (round(res_stage_totals["A"]*0.7,2), (150+13,242+23)),
    "方案B+Q": (round(res_stage_totals["B"]*0.7,2), (197+13,318+23)),
}
mid=lambda c:round((c[0]+c[1])/2,2)
for k,(r,c) in stages_all.items():
    elim=round(100-r,2)
    eff=round(elim/mid(c),4) if mid(c)>0 else None
    print(f"{k:22s}: 投入={c[0]}~{c[1]} (mid={mid(c)}), 剩余敞口={r:.2f} ({r:.2f}%), 累计消除={elim:.2f} ({elim:.2f}%), 消除分/人中位人日={eff}")

# 批次边际消除与人日边际效率（按顺序批次1->批次2->批次3）
e1=round(100-res_stage_totals["B1_only"],2)
e2=round(res_stage_totals["B1_only"]-res_stage_totals["B1_B2full"],2)
e3=round(res_stage_totals["B1_B2full"]-res_stage_totals["B"],2)
print(f"\n批次顺序消除: E1={e1}, E2={e2}, E3={e3}, sum={round(e1+e2+e3,2)} == {round(100-res_stage_totals['B'],2)}")
for nm,e,c in [("批次1",e1,(67,116)),("批次2",e2,(95,145)),("批次3",e3,(35,57))]:
    print(f"  {nm}: 消除{e}分, 人日{c[0]}~{c[1]}(mid {mid(c)}), 边际效率={round(e/mid(c),4)}")
# A内部边际（批次1 -> 准入门内批次2九项 -> 非准入门8项）
e_b2a=round(res_stage_totals["B1_only"]-res_stage_totals["A"],2)
e_nongate=round(res_stage_totals["A"]-res_stage_totals["B"],2)
c_b2a=(150-67,242-116)
assert c_b2a==(83,126)
assert round(e1+e_b2a,2)==round(100-res_stage_totals["A"],2)
assert round(e1+e_b2a+e_nongate,2)==round(100-res_stage_totals["B"],2)
print(f"  准入门内批次2九项: 消除{e_b2a}分, 人日{c_b2a} (mid {mid(c_b2a)}), 效率={round(e_b2a/mid(c_b2a),4)}")
print(f"  非准入门8项(A->B): 消除{e_nongate}分, 人日47~76 (mid 61.5), 效率={round(e_nongate/61.5,4)}")
# 非准入门8项对数据资产残余敞口的消除比例
d1_res_A=dim_rows[0][2]["A"]; d1_res_B=dim_rows[0][2]["B"]
d5_res_A=dim_rows[4][2]["A"]; d5_res_B=dim_rows[4][2]["B"]
print(f"  非准入门对剩余数据资产敞口消除: {d1_res_A:.2f}->{d1_res_B:.2f}, 降幅{round((d1_res_A-d1_res_B)/d1_res_A*100,2)}%")
print(f"  非准入门对剩余运维成本敞口消除: {d5_res_A:.2f}->{d5_res_B:.2f}, 降幅{round((d5_res_A-d5_res_B)/d5_res_A*100,2)}%")
print(f"  方案A后D5运维残余占总残余比例: {round(d5_res_A/res_stage_totals['A']*100,2)}%")

# 期望损失模型（内部全程用未舍入浮点计算，输出时才四舍五入，确保闭合）
events_base = {
    0: [("媒体覆盖/误删/备份互覆致不可逆数据损失",0.35,40.0)], # 14.0
    1: [("供应链投毒或沙箱降级致宿主/媒体目录被控",0.06,120.0)], # 7.2
    2: [("订阅/转存/状态错乱手工清理重建",0.50,12.0),("RPC挂死/OOM/迁移重启循环致不可用与恢复",0.80,6.0),("串集与剧集层级损坏人工修复库结构",0.40,12.0)], # 15.6
    3: [("网盘风控封禁迁移源/申诉/重建挂载",0.45,12.0),("凭据泄露轮换与审计",0.20,6.0)], # 6.6
    4: [("诊断现场丢失手工复现/备份IO与磁盘清理",0.60,6.0)], # 3.6
}
L_base=[]
for i in range(5):
    evs=events_base[i]
    s0=sum(p*l for _,p,l in evs)
    L_base.append(s0)
    print(f"基线L_base[{i}] = "+" + ".join(f"{p}×{l}={round(p*l,2)}" for _,p,l in evs)+f" = {s0}")
L_tot=sum(L_base)
print("基线年度事故期望损失合计 L_base =",round(L_tot,4))

rework_rates={"C":0.40,"A":0.20,"B":0.13,"A+Q":0.10,"B+Q":0.07}
maint_Q={"C":0.0,"A":0.0,"B":0.0,"A+Q":2.0,"B+Q":2.0}

ratio_dim={
    "C":[1.0]*5,
    "A":[dim_rows[i][2]["A"]/dim_rows[i][1] for i in range(5)],
    "B":[dim_rows[i][2]["B"]/dim_rows[i][1] for i in range(5)],
    "A+Q":[dim_res_Q(dim_rows[i][2]["A"])/dim_rows[i][1] for i in range(5)],
    "B+Q":[dim_res_Q(dim_rows[i][2]["B"])/dim_rows[i][1] for i in range(5)],
}
costs={"C":(0,0),"A":(150,242),"B":(197,318),"A+Q":(163,265),"B+Q":(210,341)}
assert (150+13,242+23)==(163,265) and (197+13,318+23)==(210,341)

annual_exact={}
annual_inc={}
print("\n=== 年度总期望代价与回收期（继续加功能情景，内部未舍入）===")
for k in ["C","A","B","A+Q","B+Q"]:
    inc_loss=sum(L_base[i]*ratio_dim[k][i] for i in range(5))
    rework=75*rework_rates[k]
    mt=maint_Q[k]
    tot=inc_loss+rework+mt
    annual_exact[k]=tot
    annual_inc[k]=inc_loss
    c=costs[k]
    print(f"{k:4s}: 一次性投入={c[0]}~{c[1]}(mid {mid(c)}) | 事故期望损失={inc_loss:.4f} + 返工放大={rework:.4f} + Q维护={mt:.1f} = 年总期望代价 {tot:.4f} | 3年累计(未折现)={mid(c)+3*tot:.2f} | 5年累计={mid(c)+5*tot:.2f} | 8年累计={mid(c)+8*tot:.2f}")

af5=(1-(1+0.05)**-5)/0.05
print(f"\n5%折现率5年年金系数={af5:.6f}，NPV5（一次性投入+5年年金现值）:")
for k in ["C","A","B","A+Q","B+Q"]:
    print(f"  {k:4s}: {mid(costs[k])+annual_exact[k]*af5:.2f}")

print("\n=== 相对现状C的年度节约、简单回收期与Q增量回收期 ===")
for k in ["A","B","A+Q","B+Q"]:
    saved=annual_exact["C"]-annual_exact[k]
    pb=mid(costs[k])/saved
    print(f"{k:4s} vs C: 年净避免损失={saved:.4f} 人日当量/年, 简单回收期={pb:.2f} 年, 5年累计净节约={5*saved-mid(costs[k]):.2f} 人日当量")
for base,qk in [("A","A+Q"),("B","B+Q")]:
    qs=annual_exact[base]-annual_exact[qk]
    qpb=18.0/qs
    print(f"Q包增量（{base}->{qk}）：增量投入13~23(mid 18)人日，年净减少代价={qs:.4f}人日当量/年，Q增量简单回收期={qpb:.2f}年({qpb*12:.1f}个月)")

# 尾部重灾修正：D2单次极端损失从120人日当量上调至400人日当量，概率仍为6%
L_d2_tail=0.06*400
print(f"\n=== 尾部重灾敏感性（D2单次损失120->400人日当量，D2基线年期望损失7.2->{L_d2_tail}）===")
for k in ["C","A","B","A+Q","B+Q"]:
    new_inc=annual_inc[k] - 7.2*ratio_dim[k][1] + L_d2_tail*ratio_dim[k][1]
    new_tot=new_inc+75*rework_rates[k]+maint_Q[k]
    print(f"{k:4s}: 事故期望损失={new_inc:.4f}, 年总期望代价={new_tot:.4f}, 3年累计={mid(costs[k])+3*new_tot:.2f}, 5年累计={mid(costs[k])+5*new_tot:.2f}")

for rmb in [400,1200,1500]:
    print(f"折算参考 @¥{rmb}/人日: C年期望代价=¥{annual_exact['C']*rmb:,.0f}/年, B+Q年期望代价=¥{annual_exact['B+Q']*rmb:,.0f}/年, B一次性投入中位(257.5人日)折¥{257.5*rmb:,.0f}")

# RPO/RTO 算术模型自证
def rto_est(db_gb, ichk_mbps, copy_mbps):
    ic_time=db_gb*1024/ichk_mbps
    copy_eq=3.5*db_gb*1024/copy_mbps
    pure_sec=5*ic_time+copy_eq
    return round(ic_time,1),round(copy_eq,1),round(pure_sec,1),round(pure_sec/60,1)
for label,ic,cp in [("SSD(80MB/s校验,100MB/s拷贝)",80,100),("机械盘/低功耗NAS(25MB/s校验,50MB/s拷贝)",25,50)]:
    for gb in [0.5,1.0,1.5]:
        t=rto_est(gb,ic,cp)
        print(f"统一备份恢复[{label}] DB={gb}GB: 单次校验{t[0]}s, 拷贝/VACUUM合计{t[1]}s, 纯IO+校验耗时={t[2]}s({t[3]}min, 不含重启/Import/迁移)")

# Q包纯缺陷逃逸拦截收益（独立口径）
saved_per_yr=8*(4.0-0.5)
print(f"Q包纯缺陷逃逸拦截收益（独立口径）：年拦截8个×净省(4-0.5)=3.5人日 => 年省{saved_per_yr}人日, Q中位投入18人日回收={round(18/saved_per_yr,2)}年({round(18/saved_per_yr*12,1)}个月)")

# 能耗与硬盘持续运转估算自证
for dp in [5,8]:
    kwh=dp*24*365/1000
    print(f"单盘24h连续运转多耗功率{dp}W => 年增耗电{kwh:.2f}kWh/年(¥{kwh*0.6:.2f}@0.6元/kWh); 年多运转时长={24*365-8*365}h(假设原每日休眠16h)...")
# 修正公式：若原方案每天可休眠16h(运转8h)，现24h运转 -> 多运转16h/天 = 5840h/年
for dp in [5,8]:
    kwh=dp*16*365/1000
    print(f"对比原每日休眠16h：单盘每天多连续运转16h、ΔP={dp}W => 年增电耗={dp}×16×365/1000={kwh:.1f}kWh/年(¥{kwh*0.6:.1f}@0.6元/kWh), 年多转{16*365}小时盘轴")
