<script setup lang="ts">
import DialogItem from './DialogItem.vue'
import { dialogState } from '../dialog'
</script>

<template>
  <DialogItem v-for="req in dialogState.items" :key="req.id" :req="req" />
</template>
