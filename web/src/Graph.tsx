import { useEffect, useRef } from 'react';
import cytoscape, { Core, ElementDefinition } from 'cytoscape';
import { Entity, GraphData, KIND_NAMES, RELATION_NAMES } from './api';

const COLORS: Record<string, string> = { host: '#247b80', service: '#4e66c8', endpoint: '#967139', domain: '#8760b4', route: '#b66258', resource: '#617c58', account: '#7a738f', document: '#78838c' };
interface Props { data: GraphData; selected?: string; onSelect: (id: string) => void; onRelation: (id: string, aggregate?: Record<string, unknown>) => void; layoutKey: number; traffic: boolean; onCount?: (n: number) => void; storageKey: string }

export default function AssetGraph({ data, selected, onSelect, onRelation, layoutKey, traffic, storageKey }: Props) {
  const container = useRef<HTMLDivElement>(null);
  const cy = useRef<Core>();
  const select = useRef(onSelect); select.current = onSelect;
  const relation = useRef(onRelation); relation.current = onRelation;
  const lastLayout = useRef(-1);
  const generationKey = useRef(storageKey);

  useEffect(() => {
    if (!container.current) return;
    const instance = cytoscape({ container: container.current, minZoom: .22, maxZoom: 2.5, wheelSensitivity: .18,
      style: [
        { selector: 'node', style: { 'background-color': '#fff', 'border-color': 'data(color)', 'border-width': 2, 'shape': 'round-rectangle', width: 152, height: 62, label: 'data(label)', color: '#263747', 'font-size': 11, 'font-family': 'system-ui', 'text-wrap': 'wrap', 'text-max-width': '134px', 'text-valign': 'center', 'text-halign': 'center', 'overlay-opacity': 0 } },
        { selector: 'node[kind="host"]', style: { 'background-color': '#edf8f7', height: 72, 'border-width': 2.5 } },
        { selector: 'node[?group]', style: { 'shape': 'round-rectangle', 'background-color': '#f0f3f7', 'background-opacity': .6, 'border-color': '#cad4de', 'border-style': 'dashed', 'border-width': 1, color: '#6d7f8c', 'font-size': 12, 'text-valign': 'top', 'text-halign': 'center', padding: '30px' } },
        { selector: 'node.selected', style: { 'border-color': '#172e43', 'border-width': 4, 'background-color': '#eef4ff', 'z-index': 10 } },
        { selector: '.muted', style: { opacity: .22 } },
        { selector: 'edge', style: { width: 1.4, 'line-color': '#a3b4c2', 'target-arrow-color': '#a3b4c2', 'target-arrow-shape': 'triangle', 'curve-style': 'bezier', label: '', 'font-size': 10, color: '#596d7e', 'text-background-color': '#f7f9fc', 'text-background-opacity': .94, 'text-background-padding': '4px', 'text-rotation': 'autorotate', 'overlay-opacity': 0 } },
        { selector: 'edge.highlighted, edge:selected', style: { width: 2.4, 'line-color': '#4f7195', 'target-arrow-color': '#4f7195', label: 'data(label)' } },
        { selector: 'edge[?aggregate]', style: { 'line-style': 'dashed', width: 2, label: 'data(label)' } },
      ],
    });
    cy.current = instance;
    instance.on('tap', 'node', event => { if (event.target.data('group')) relation.current(event.target.id(), event.target.data('raw')); else select.current(event.target.id()); });
    instance.on('tap', 'edge', event => relation.current(event.target.data('realId') || event.target.id(), event.target.data('aggregate') ? event.target.data('raw') : undefined));
    instance.on('dragfree', 'node', () => { const positions: Record<string, { x: number; y: number }> = {}; instance.nodes().forEach(n => { positions[n.id()] = n.position(); }); try { sessionStorage.setItem(generationKey.current, JSON.stringify(positions)); } catch { /* View persistence is optional. */ } });
    const observer = new ResizeObserver(() => instance.resize()); observer.observe(container.current);
    return () => { observer.disconnect(); instance.destroy(); cy.current = undefined; };
  }, []);

  useEffect(() => {
    const c = cy.current; if (!c) return;
    if (generationKey.current !== storageKey) { c.elements().remove(); lastLayout.current = -1; generationKey.current = storageKey; }
    const definitions: ElementDefinition[] = [];
    const ids = new Set(data.nodes.map(n => n.id));
    const groups = data.groups || [];
    for (const group of groups) {
      const id = String(group.id || ''); if (!id) continue;
      definitions.push({ data: { id: `view-group:${id}`, group: true, raw: group, label: `${String(group.name || group.label || id)}${group.member_count !== undefined ? ` · ${String(group.member_count)}` : ''}` } });
    }
    const groupFor = (n: Entity) => groups.find(g => g.id === n.group_id || (Array.isArray(g.node_ids) && g.node_ids.includes(n.id)));
    for (const n of data.nodes) {
      const group = groupFor(n);
      const title = n.name || n.id; const clipped = title.length > 29 ? `${title.slice(0, 27)}…` : title;
      definitions.push({ data: { id: n.id, label: `${KIND_NAMES[n.kind] || n.kind} · ${clipped}\n${(n.addresses || []).slice(0, 1).join('') || n.project || n.id.slice(0, 34)}`, color: COLORS[n.kind] || '#7f8a96', kind: n.kind, ...(group ? { parent: `view-group:${String(group.id)}` } : {}) } });
    }
    for (const e of data.edges) { if (ids.has(e.from_id) && ids.has(e.to_id)) definitions.push({ data: { id: e.id, realId: e.id, source: e.from_id, target: e.to_id, label: RELATION_NAMES[e.kind] || e.kind } }); }
    for (const e of data.aggregate_edges || []) {
      const source = String(e.from_id || e.source_id || e.source || ''), target = String(e.to_id || e.target_id || e.target || '');
      if (ids.has(source) && ids.has(target)) definitions.push({ data: { id: `projection:${String(e.id || `${source}-${target}`)}`, source, target, aggregate: true, raw: e, label: `${String(e.label || '回源投影')} · ${String(e.member_count || e.count || '')}` } });
    }
    const desired = new Set(definitions.map(d => String(d.data.id)));
    c.batch(() => {
      c.elements().filter(el => !desired.has(el.id())).remove();
      definitions.forEach((definition, index) => {
        const old = c.getElementById(String(definition.data.id));
        if (old.length) { old.data(definition.data); return; }
        let pos: { x: number; y: number } | undefined;
        try { pos = JSON.parse(sessionStorage.getItem(storageKey) || '{}')[String(definition.data.id)]; } catch { /* Optional. */ }
        const center = selected && c.getElementById(selected).length ? c.getElementById(selected).position() : { x: 380, y: 260 };
        const angle = index * 2.39996;
        c.add({ ...definition, position: pos || { x: center.x + Math.cos(angle) * (150 + index * 8), y: center.y + Math.sin(angle) * (110 + index * 7) } });
      });
    });
    if (lastLayout.current !== layoutKey && data.nodes.length) {
      lastLayout.current = layoutKey;
      c.layout(traffic ? { name: 'breadthfirst', directed: true, spacingFactor: 1.45, padding: 60, animate: false } : { name: 'cose', nodeRepulsion: () => 18000, idealEdgeLength: () => 140, componentSpacing: 100, padding: 55, animate: false, randomize: false }).run();
      c.fit(undefined, 45);
    }
  }, [data, layoutKey, traffic, storageKey]);

  useEffect(() => {
    const c = cy.current; if (!c) return;
    c.elements().removeClass('selected muted highlighted');
    if (!selected) return;
    const node = c.getElementById(selected); if (!node.length) return;
    c.elements().addClass('muted'); node.closedNeighborhood().removeClass('muted'); node.addClass('selected'); node.connectedEdges().addClass('highlighted'); node.parents().removeClass('muted');
  }, [selected, data]);

  return <div className="graph-canvas" ref={container} role="img" aria-label={`资产关系图，${data.nodes.length} 个实体；可在右侧关联列表中用键盘浏览`} />;
}
