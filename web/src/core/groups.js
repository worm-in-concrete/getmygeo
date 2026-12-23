// groups.js — плоский ListInfo[] → секции для UI.
//
// Чистая функция. Знает про поля ListInfo (group, type), но
// не про DOM и не про LuCI. Тестируется в Node.

export function groupLists(lists) {
    var buckets = Object.create(null);
    var groupOrder = [];

    lists.forEach(function (l) {
        var g = l.group || '';
        if (!buckets[g]) {
            buckets[g] = { ip: [], domain: [] };
            if (g) groupOrder.push(g);
        }
        var kind = l.type === 'domain' ? 'domain' : 'ip';
        buckets[g][kind].push(l);
    });

    // Порядок групп в UCI — от старых к новым. Пользователь
    // ожидает видеть свежее вверху, поэтому переворачиваем.
    groupOrder.reverse();

    var sections = groupOrder.map(function (g) {
        return {
            name: g,
            ip: buckets[g].ip,
            domain: buckets[g].domain,
        };
    });

    // Списки без группы — всегда в самом низу, одним блоком.
    if (buckets['']) {
        sections.push({
            name: '',
            ip: buckets[''].ip,
            domain: buckets[''].domain,
        });
    }

    return sections;
}