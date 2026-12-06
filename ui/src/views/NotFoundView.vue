<template>
    <section class="card" aria-labelledby="nf-h">
        <div class="card-body nf">
            <h1 id="nf-h">Page not found</h1>
            <p class="muted">There is nothing at this address. Service addresses look like <code>/services/&lt;namespace&gt;/&lt;name&gt;</code>.</p>
            <p><RouterLink :to="{ name: 'inventory' }">Go to all services</RouterLink></p>
        </div>
    </section>
</template>

<style lang="scss" scoped>
.nf {
    display: flex;
    flex-direction: column;
    gap: 8px;

    h1 {
        font-size: 18px;
        font-weight: 650;
    }
}
</style>
