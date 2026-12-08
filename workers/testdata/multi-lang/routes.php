<?php

use Illuminate\Support\Facades\Route;

$dsn = env('DATABASE_URL');

Route::prefix('/v1/orders')->group(function () {
    Route::post('/', [OrderController::class, 'store']);
    Route::get('/{id}', [OrderController::class, 'show']);
});
